#!/usr/bin/env bash
# =============================================================================
# Run an invoice-generator command in Kubernetes as a one-off Job.
#
# The Job is built from the invoice-generator CronJob, so image, volumes,
# environment, security context and node placement are exactly those of
# the daily run. `kubectl create job --from=cronjob/...` takes no
# arguments, so the Job is rendered, its arguments are set with jq, and
# then it is created.
#
# Usage:
#   k8s/invoice.sh [-n namespace] preview <definition>     render without a number
#   k8s/invoice.sh [-n namespace] issue <definition>...    issue offers and
#                                                          one-off invoices,
#                                                          approve recurring ones
#   k8s/invoice.sh [-n namespace] run [--dry-run]          the daily run, now
#   k8s/invoice.sh [-n namespace] send <number>            send an issued document again
#   k8s/invoice.sh [-n namespace] send <number> --record-only --note "handed over"
#   k8s/invoice.sh [-n namespace] void <number> --reason "…"
#   k8s/invoice.sh [-n namespace] ledger [verify|import] [--kind K] [--year Y]
#
# The namespace defaults to the one deployment whose CronJob carries the
# label app.kubernetes.io/name=invoice-generator; pass -n when the
# cluster runs more than one.
#
# The kubeconfig is never baked into this script: kubectl uses KUBECONFIG
# when it is set. Otherwise the script asks which kubeconfig in ~/.kube
# to use (a workstation with several clusters must not silently talk to
# the wrong one), so the cluster choice stays a property of the run, not
# of the script.
#
# <definition> is a name in the invoices volume (acme-relaunch). Every
# flag of the command passes through, e.g. --dry-run. The Job has
# backoffLimit 0 (a failed command is reported, not retried) and is
# removed after an hour; its log stays in the cluster's log store. The
# exit code is the command's. A manual Job may overlap the daily run: the
# ledger lock makes that safe.
# =============================================================================

set -euo pipefail

usage() {
  sed -n '/^# Usage:/,/^# The namespace defaults/p' "$0" | sed -e 's/^# \{0,1\}//' -e '$d'
  exit 2
}

NAMESPACE=""
if [[ "${1:-}" == "-n" || "${1:-}" == "--namespace" ]]; then
  [[ $# -ge 3 ]] || usage
  NAMESPACE="$2"
  shift 2
fi

case "${1:-}" in
  preview | issue | run | send | void | ledger) ;;
  -h | --help | help) usage ;;
  *)
    echo "Unknown command: ${1:-}" >&2
    usage
    ;;
esac

for tool in kubectl jq; do
  command -v "$tool" >/dev/null || {
    echo "$tool is required" >&2
    exit 1
  }
done

# =============================================================================
# kubectl configuration
# =============================================================================

# The kubeconfigs in ~/.kube, with the context each one selects. Obvious
# backups are skipped; a file that kubectl cannot read shows no context.
kubeconfig_files() {
  local f base ctx seen=$'\n'
  for f in "$HOME/.kube/config" "$HOME"/.kube/*; do
    [[ -f "$f" ]] || continue
    base="$(basename "$f")"
    case "$base" in
      *.bak | *.bak.* | *.backup | *.old | *.broken) continue ;;
    esac
    case "$seen" in *$'\n'"$f"$'\n'*) continue ;; esac
    seen+="$f"$'\n'
    ctx="$(kubectl --kubeconfig "$f" config current-context 2>/dev/null || true)"
    printf '%s\t%s\n' "$f" "$ctx"
  done
}

# choose_kubeconfig lets the user pick a kubeconfig when KUBECONFIG is
# not set: a workstation with several clusters must not silently talk to
# the wrong one. It prints the chosen path.
choose_kubeconfig() {
  local -a files=() contexts=()
  local f ctx
  while IFS=$'\t' read -r f ctx; do
    files+=("$f")
    contexts+=("$ctx")
  done < <(kubeconfig_files)

  if ((${#files[@]} == 0)); then
    echo "No kubeconfig in ~/.kube: set KUBECONFIG" >&2
    return 1
  fi
  if ((${#files[@]} == 1)); then
    echo "Using kubeconfig ${files[0]} (KUBECONFIG is not set)" >&2
    printf '%s' "${files[0]}"
    return 0
  fi
  # openable, not merely present in /dev
  if ! { exec 9</dev/tty; } 2>/dev/null; then
    echo "KUBECONFIG is not set and there is no terminal to ask; set it, e.g.:" >&2
    printf '  export KUBECONFIG=%s\n' "${files[0]}" >&2
    return 1
  fi
  exec 9<&-

  local filter="" choice i j
  while :; do
    local -a shown=()
    i=0
    {
      echo
      if [[ -n "$filter" ]]; then
        echo "Kubeconfigs in ~/.kube matching \"$filter\":"
      else
        echo "KUBECONFIG is not set. Kubeconfigs in ~/.kube:"
      fi
      for f in "${files[@]}"; do
        if [[ -n "$filter" ]] && ! printf '%s' "$f" | grep -qiF -- "$filter"; then
          continue
        fi
        if ((${#shown[@]} == 25)); then
          echo "  … more; type to filter"
          break
        fi
        shown+=("$f")
        i=$((${#shown[@]}))
        ctx=""
        for ((j = 0; j < ${#files[@]}; j++)); do
          if [[ "${files[$j]}" == "$f" ]]; then
            ctx="${contexts[$j]}"
            break
          fi
        done
        printf '  %2d) %s%s\n' "$i" "$f" "${ctx:+  [$ctx]}"
      done
      if ((${#shown[@]} == 0)); then
        echo "  (nothing matches)"
      fi
    } >&2

    if ((${#shown[@]} > 0)); then
      printf 'Select [1-%d], type to filter, or q to quit: ' "${#shown[@]}" >&2
    else
      printf 'No match — type another filter, or q to quit: ' >&2
    fi
    if ! { exec 9</dev/tty; } 2>/dev/null || ! IFS= read -r choice <&9; then
      echo >&2
      echo "Cannot read from the terminal; set KUBECONFIG." >&2
      return 1
    fi
    exec 9<&-
    case "$choice" in
      q | Q) return 1 ;;
    esac
    if [[ "$choice" =~ ^[0-9]+$ ]] && ((${#shown[@]} > 0)) && ((choice >= 1 && choice <= ${#shown[@]})); then
      printf '%s' "${shown[$((choice - 1))]}"
      return 0
    fi
    if [[ -n "$choice" ]]; then
      filter="$choice"
    fi
  done
}

if [[ -z "${KUBECONFIG:-}" ]]; then
  selected="$(choose_kubeconfig)" || exit 1
  export KUBECONFIG="$selected"
fi

# Find the deployment: the CronJob carries the label. One match, or -n.
if [[ -z "$NAMESPACE" ]]; then
  namespaces="$(kubectl get cronjob --all-namespaces \
    -l app.kubernetes.io/name=invoice-generator \
    -o jsonpath='{range .items[*]}{.metadata.namespace}{"\n"}{end}')"
  count=0
  [[ -n "$namespaces" ]] && count="$(printf '%s\n' "$namespaces" | grep -c .)"
  case "$count" in
    1)
      NAMESPACE="$namespaces"
      ;;
    0)
      echo "No CronJob with label app.kubernetes.io/name=invoice-generator found" >&2
      exit 1
      ;;
    *)
      echo "Several invoice-generator CronJobs found:" >&2
      printf '  %s\n' $namespaces >&2
      echo "Pass -n <namespace>." >&2
      exit 1
      ;;
  esac
fi

cronjobs="$(kubectl -n "$NAMESPACE" get cronjob -l app.kubernetes.io/name=invoice-generator -o name)"
cronjob="${cronjobs%%$'\n'*}"
if [[ -z "$cronjob" ]]; then
  echo "No invoice-generator CronJob in namespace $NAMESPACE" >&2
  exit 1
fi

job="invoice-$1-$(date +%Y%m%d-%H%M%S)"
# One JSON string per argument; jq's own --args chokes on flags such as
# --dry-run, so the arguments are read as raw lines instead.
args="$(printf '%s\n' "$@" | jq -R . | jq -sc .)"

kubectl -n "$NAMESPACE" create job "$job" --from="$cronjob" --dry-run=client -o json |
  jq --argjson args "$args" '
    .spec.template.spec.containers[0].args = $args
    | .spec.backoffLimit = 0
    | .spec.ttlSecondsAfterFinished = 3600' |
  kubectl create -f - >/dev/null
echo "Job $NAMESPACE/$job: invoice $*" >&2

# A Job's true/false conditions, e.g. "Complete " or "Failed ".
job_state() {
  kubectl -n "$NAMESPACE" get job "$1" \
    -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type}{" "}{end}' 2>/dev/null || true
}

# Wait for the Job's pod and for its container to start — the first run
# may have to pull the image — then follow the log. Asking for the log
# while the container is still being created is a server error, not the
# command's output.
pod=""
container_state=""
for ((i = 0; i < 300; i++)); do
  pod="$(kubectl -n "$NAMESPACE" get pods -l "job-name=$job" \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)"
  if [[ -n "$pod" ]]; then
    container_state="$(kubectl -n "$NAMESPACE" get pod "$pod" \
      -o jsonpath='{.status.containerStatuses[0].state}' 2>/dev/null || true)"
    case "$container_state" in
      *running* | *terminated* | *ImagePull* | *ErrImagePull* | *CrashLoop* | *CreateContainerError*) break ;;
    esac
  else
    case "$(job_state "$job")" in *Complete* | *Failed*) break ;; esac
  fi
  sleep 2
done

if [[ -n "$pod" ]]; then
  kubectl -n "$NAMESPACE" logs -f "pod/$pod" || true
fi

for ((i = 0; i < 60; i++)); do
  case "$(job_state "$job")" in
    *Complete*) exit 0 ;;
    *Failed*)
      echo "Job $job failed (see its log above)" >&2
      [[ -n "$pod" ]] && echo "  kubectl -n $NAMESPACE describe pod $pod" >&2
      exit 1
      ;;
  esac
  sleep 2
done
echo "Job $job has not finished; check: kubectl -n $NAMESPACE get job $job" >&2
exit 1
