package main

// The commands return their errors and only main exits (A6), so a whole
// command line runs inside the test process: execute returns the exit
// code instead of ending it. The other CLI tests run the built binary;
// these cover the same behavior without a process per command.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capture runs f with stdout and stderr redirected to files and returns
// what it printed. The tests of this package do not run in parallel.
func capture(t *testing.T, f func()) (stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	outFile, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	func() {
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
		f()
	}()
	if err := outFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errFile.Close(); err != nil {
		t.Fatal(err)
	}
	return readFile(t, outFile.Name()), readFile(t, errFile.Name())
}

func TestExecuteExitCodesAndMessages(t *testing.T) {
	cases := []struct {
		name string
		args []string
		code int
		// stderr is the exact text on stderr, when set; stdout must
		// contain stdoutHas.
		stderr    string
		stdoutHas string
	}{
		{"no command shows the help and fails", nil, 1, "", "USAGE"},
		{"help", []string{"help"}, 0, "", "USAGE"},
		{"-h", []string{"-h"}, 0, "", "USAGE"},
		{"version", []string{"version"}, 0, "", "invoice "},
		{"unknown command", []string{"bogus"}, 1, "Unknown command \"bogus\" — see invoice help\n", ""},
		{"usage line without the Error prefix", []string{"issue"}, 1,
			"Usage: invoice issue <definition>... | --pending — issue offers and one-off invoices, approve recurring definitions\n", ""},
		{"an error with the Error prefix", []string{"run", "extra"}, 1,
			"Error: run takes no arguments (got 1) — to issue a definition, use invoice issue <definition>\n", ""},
		{"a refused flag is exit code 2", []string{"issue", "-nosuchflag", "x"}, 2, "", ""},
		{"-h of a command is not an error", []string{"issue", "-h"}, 0, "", ""},
		{"unknown ledger command", []string{"ledger", "bogus"}, 1,
			"Unknown ledger command \"bogus\" (expected list, verify or import)\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var code int
			stdout, stderr := capture(t, func() { code = execute(tc.args) })
			if code != tc.code {
				t.Errorf("exit code %d, want %d (stderr %q)", code, tc.code, stderr)
			}
			if tc.stderr != "" && stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
			if !strings.Contains(stdout, tc.stdoutHas) {
				t.Errorf("stdout lacks %q: %.200s", tc.stdoutHas, stdout)
			}
		})
	}

	// The old commands say where they went, as one message.
	_, stderr := capture(t, func() {
		if code := execute([]string{"generate"}); code != 1 {
			t.Errorf("generate: exit code %d", code)
		}
	})
	if !strings.HasPrefix(stderr, "Error: \"invoice generate\" was replaced") || !strings.HasSuffix(stderr, "docs/design/issuing.md.\n") {
		t.Errorf("the replaced-command message: %q", stderr)
	}
}

// A command that cannot run reports its failure as an error code and
// leaves the process alone: in-process, a failed issue and the next
// command run one after the other in the same test.
func TestExecuteRunsCommandsInProcess(t *testing.T) {
	requireFonts(t)
	dir, data, _ := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	t.Setenv("INVOICE_DATA_DIR", data)
	t.Chdir(dir)

	run := func(args ...string) (code int, stdout, stderr string) {
		stdout, stderr = capture(t, func() { code = execute(args) })
		return code, stdout, stderr
	}

	if code, _, stderr := run("issue", "-fpdf", "nosuchdefinition"); code != 1 || !strings.Contains(stderr, "nosuchdefinition") {
		t.Errorf("issue of an unknown definition: code %d, stderr %q", code, stderr)
	}
	code, stdout, stderr := run("issue", "-fpdf", "hosting")
	if code != 0 || !strings.Contains(stdout, "Issued invoice "+num("inv", 1)) {
		t.Fatalf("issue: code %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if code, stdout, _ := run("ledger", "list"); code != 0 || !strings.Contains(stdout, num("inv", 1)) {
		t.Errorf("ledger list: code %d, stdout %q", code, stdout)
	}
	// Each failure of a batch is printed when it happens; the count
	// closes the command.
	code, _, stderr = run("send", num("inv", 7))
	if code != 1 || !strings.Contains(stderr, "is not in the ledger") || !strings.HasSuffix(stderr, "1 problem(s) — see the errors above\n") {
		t.Errorf("send of an unknown number: code %d, stderr %q", code, stderr)
	}
}
