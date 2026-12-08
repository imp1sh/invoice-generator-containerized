// Package pdfattach embeds electronic invoice data into an existing PDF.
package pdfattach

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// attachmentName is the conventional file name of the embedded CII XML.
const attachmentName = "factur-x.xml"

// The standard sRGB ICC profile anchors the document colours: PDF/A
// requires a colour output intent. It is the profile ghostscript ships
// and is freely redistributable.
//
//go:embed srgb.icc
var srgbICC []byte

// EmbedFacturX adds xml to pdfPath as the conventional factur-x.xml
// attachment while preserving the already-rendered PDF pages and layout.
// title and profile feed the PDF/A-3B XMP identification so validators
// (veraPDF, Mustang, AP systems) can recognize the hybrid Factur-X
// document.
func EmbedFacturX(ctx context.Context, pdfPath string, xml []byte, title, profile string) error {
	if len(xml) == 0 {
		return fmt.Errorf("cannot embed empty Factur-X XML")
	}
	in, err := os.Open(pdfPath)
	if err != nil {
		return fmt.Errorf("could not open rendered PDF: %w", err)
	}
	// Stateless: otherwise pdfcpu creates and reads a per-user config
	// directory (writing a config file and a font into $HOME) and panics if
	// that directory is not writable or its config.yml is invalid.
	conf := model.NewStatelessConfiguration()
	conf.Cmd = model.ADDATTACHMENTS
	pdfCtx, err := api.ReadValidateAndOptimize(ctx, in, conf, nil)
	closeErr := in.Close()
	if err != nil {
		return fmt.Errorf("could not read rendered PDF: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("could not close rendered PDF: %w", closeErr)
	}
	if err := pdfCtx.LocateNameTree("EmbeddedFiles", true); err != nil {
		return fmt.Errorf("could not prepare PDF attachments: %w", err)
	}

	attachment := model.Attachment{
		Reader: bytes.NewReader(xml),
		ID:     attachmentName,
		Desc:   "Factur-X / ZUGFeRD e-invoice (CII XML, BASIC profile)",
	}
	fileSpec, err := pdfCtx.NewFileSpecDictForAttachment(ctx, attachment)
	if err != nil {
		return fmt.Errorf("could not create Factur-X attachment: %w", err)
	}
	embeddedRef, found := fileSpec.DictEntry("EF").Find("F")
	if !found {
		return fmt.Errorf("could not locate Factur-X embedded file stream")
	}
	embedded, _, err := pdfCtx.DereferenceStreamDict(embeddedRef)
	if err != nil {
		return fmt.Errorf("could not update Factur-X embedded file stream: %w", err)
	}
	embedded.InsertName("Subtype", "text/xml")
	// Factur-X requires the invoice XML to be an associated alternative
	// representation of the visible PDF, not merely a generic attachment.
	fileSpec.InsertName("AFRelationship", "Alternative")
	ref, err := pdfCtx.IndRefForNewObject(fileSpec)
	if err != nil {
		return fmt.Errorf("could not register Factur-X attachment: %w", err)
	}
	nameMap := model.NameMap{attachment.ID: []types.Dict{fileSpec}}
	if err := pdfCtx.Names["EmbeddedFiles"].Add(ctx, pdfCtx.XRefTable, attachment.ID, *ref, nameMap, []string{"F", "UF"}); err != nil {
		return fmt.Errorf("could not index Factur-X attachment: %w", err)
	}
	catalog, err := pdfCtx.Catalog()
	if err != nil {
		return fmt.Errorf("could not read PDF catalog: %w", err)
	}
	catalog.Update("AF", types.Array{*ref})

	// PDF/A-3B identity: the XMP declares the PDF/A flavour, the
	// Factur-X profile properties and the legacy ZUGFeRD 1.0 entries
	// for old readers; the sRGB output intent anchors the colours.
	// veraPDF and other strict validators reject a hybrid without both.
	if err := addPDFAIdentity(pdfCtx, title, profile, attachmentName); err != nil {
		return fmt.Errorf("could not add the PDF/A identity: %w", err)
	}

	// Stage next to the real file: renderers write through a symlinked or
	// "link/.." output path, while filepath.Dir cleans ".." lexically and
	// renaming onto the link would replace it.
	target, err := filepath.EvalSymlinks(pdfPath)
	if err != nil {
		return fmt.Errorf("could not resolve rendered PDF path: %w", err)
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".invoice-zugferd-*.pdf")
	if err != nil {
		return fmt.Errorf("could not stage ZUGFeRD PDF: %w", err)
	}
	outPath := out.Name()
	keep := false
	defer func() {
		_ = out.Close()
		if !keep {
			_ = os.Remove(outPath)
		}
	}()
	if err := api.Write(ctx, pdfCtx, out, conf); err != nil {
		return fmt.Errorf("could not write ZUGFeRD PDF: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("could not close ZUGFeRD PDF: %w", err)
	}
	// os.CreateTemp creates the file with mode 0600, so the replaced PDF
	// keeps owner-only permissions without a chmod that could fail after
	// the rename on filesystems without Unix modes.
	if err := os.Rename(outPath, target); err != nil {
		return fmt.Errorf("could not replace rendered PDF with ZUGFeRD PDF: %w", err)
	}
	keep = true
	return nil
}

// xmpHead is the packet preamble; the begin attribute carries the real
// U+FEFF byte order mark, which cannot live inside a raw string literal.
const xmpHead = "<?xpacket begin=\"\ufeff\" id=\"W5M0MpCehiHzreSzNTczkc9d\"?>"

// xmpBody carries the PDF/A identification, the Factur-X profile
// properties and the legacy ZUGFeRD 1.0 entries (order matters, the
// placeholders are: title, profile, filename, filename, profile).
const xmpBody = `
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="invoice-generator">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:dc="http://purl.org/dc/elements/1.1/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:pdf="http://ns.adobe.com/pdf/1.3/"
    xmlns:pdfaid="http://www.aiim.org/pdfa/ns/id/"
    xmlns:fx="urn:factur-x:pdf:Schema"
    xmlns:zf="urn:ferd:pdfa:CrossIndustryDocument:invoice:1c0">
   <dc:title><rdf:Alt><rdf:li xml:lang="x-default">%s</rdf:li></rdf:Alt></dc:title>
   <dc:format>application/pdf</dc:format>
   <xmp:CreatorTool>invoice-generator</xmp:CreatorTool>
   <pdf:Producer>invoice-generator</pdf:Producer>
   <pdfaid:part>3</pdfaid:part>
   <pdfaid:conformance>B</pdfaid:conformance>
   <fx:DocumentType>INVOICE</fx:DocumentType>
   <fx:DocumentTypeVersion>1.0</fx:DocumentTypeVersion>
   <fx:Version>1.0</fx:Version>
   <fx:Profile>%s</fx:Profile>
   <fx:DocumentFileName>%s</fx:DocumentFileName>
   <zf:DocumentType>INVOICE</zf:DocumentType>
   <zf:DocumentFileName>%s</zf:DocumentFileName>
   <zf:Version>1.0</zf:Version>
   <zf:ConformanceLevel>%s</zf:ConformanceLevel>
  </rdf:Description>
  <rdf:Description rdf:about=""
    xmlns:pdfaExtension="http://www.aiim.org/pdfa/ns/extension/"
    xmlns:pdfaSchema="http://www.aiim.org/pdfa/ns/schema#"
    xmlns:pdfaProperty="http://www.aiim.org/pdfa/ns/property#">
   <pdfaExtension:schemas>
    <rdf:Bag>
     <rdf:li rdf:parseType="Resource">
      <pdfaSchema:schema>Factur-X PDFA Extension Schema</pdfaSchema:schema>
      <pdfaSchema:namespaceURI>urn:factur-x:pdf:Schema</pdfaSchema:namespaceURI>
      <pdfaSchema:prefix>fx</pdfaSchema:prefix>
      <pdfaSchema:property>
       <rdf:Seq>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>DocumentType</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>INVOICE</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>DocumentTypeVersion</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>The actual version of the standard applying to the document</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>Version</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>The actual version of the standard applying to the document</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>Profile</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>The conformance profile to which the document adheres</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>DocumentFileName</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>Name of the embedded XML invoice file</pdfaProperty:description>
        </rdf:li>
       </rdf:Seq>
      </pdfaSchema:property>
     </rdf:li>
     <rdf:li rdf:parseType="Resource">
      <pdfaSchema:schema>ZUGFeRD 1.0 Extension Schema</pdfaSchema:schema>
      <pdfaSchema:namespaceURI>urn:ferd:pdfa:CrossIndustryDocument:invoice:1c0</pdfaSchema:namespaceURI>
      <pdfaSchema:prefix>zf</pdfaSchema:prefix>
      <pdfaSchema:property>
       <rdf:Seq>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>ConformanceLevel</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>Conformance level of the ZUGFeRD invoice</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>DocumentType</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>Type of the ZUGFeRD document</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>DocumentFileName</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>Name of the embedded ZUGFeRD XML file</pdfaProperty:description>
        </rdf:li>
        <rdf:li rdf:parseType="Resource">
         <pdfaProperty:name>Version</pdfaProperty:name>
         <pdfaProperty:valueType>Text</pdfaProperty:valueType>
         <pdfaProperty:category>external</pdfaProperty:category>
         <pdfaProperty:description>Version of the ZUGFeRD standard</pdfaProperty:description>
        </rdf:li>
       </rdf:Seq>
      </pdfaSchema:property>
     </rdf:li>
    </rdf:Bag>
   </pdfaExtension:schemas>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>
`

// xmpPacket assembles the complete XMP metadata stream: the PDF/A-3B
// identification (pdfaid), the Factur-X profile properties (fx:), the
// legacy ZUGFeRD 1.0 entries (zf:) for old readers, and the PDF/A
// extension schema declarations. Both namespaces MUST be declared as
// extension schemas in ONE rdf:Bag — separate Description elements get
// merged by the XMP toolkit and are then rejected as duplicate
// properties. The structure is verified with veraPDF (PDF/A-3B) and the
// official Factur-X BASIC schematron.
func xmpPacket(title, profile, filename string) []byte {
	body := fmt.Sprintf(xmpBody, xmlEsc(title), xmlEsc(profile), xmlEsc(filename), xmlEsc(filename), xmlEsc(profile))
	return []byte(xmpHead + body)
}

// xmlEsc escapes the five XML metacharacters.
func xmlEsc(s string) string {
	repl := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return repl.Replace(s)
}

// addPDFAIdentity writes the catalog /Metadata XMP and /OutputIntents
// entries that declare the file a PDF/A-3B Factur-X hybrid: the XMP
// names the PDF/A flavour (part 3, conformance B) and the Factur-X
// profile, the sRGB output intent anchors the colours.
func addPDFAIdentity(pdfCtx *model.Context, title, profile, filename string) error {
	metaSD, err := pdfCtx.XRefTable.NewStreamDictForBuf(xmpPacket(title, profile, filename))
	if err != nil {
		return fmt.Errorf("could not create the XMP stream: %w", err)
	}
	metaSD.InsertName("Type", "Metadata")
	metaSD.InsertName("Subtype", "XML")
	if err := metaSD.Encode(); err != nil {
		return fmt.Errorf("could not encode the XMP stream: %w", err)
	}
	metaRef, err := pdfCtx.IndRefForNewObject(*metaSD)
	if err != nil {
		return fmt.Errorf("could not register the XMP stream: %w", err)
	}

	iccSD, err := pdfCtx.XRefTable.NewStreamDictForBuf(srgbICC)
	if err != nil {
		return fmt.Errorf("could not create the ICC profile stream: %w", err)
	}
	iccSD.InsertInt("N", 3)
	if err := iccSD.Encode(); err != nil {
		return fmt.Errorf("could not encode the ICC profile stream: %w", err)
	}
	iccRef, err := pdfCtx.IndRefForNewObject(*iccSD)
	if err != nil {
		return fmt.Errorf("could not register the ICC profile stream: %w", err)
	}

	intent := types.Dict{
		"S":                         types.Name("GTS_PDFA1"),
		"OutputCondition":           types.StringLiteral("sRGB"),
		"OutputConditionIdentifier": types.StringLiteral("sRGB"),
		"Info":                      types.StringLiteral("sRGB"),
		"RegistryName":              types.StringLiteral("http://www.color.org"),
		"DestOutputProfile":         *iccRef,
	}
	intentRef, err := pdfCtx.IndRefForNewObject(intent)
	if err != nil {
		return fmt.Errorf("could not register the output intent: %w", err)
	}

	catalog, err := pdfCtx.Catalog()
	if err != nil {
		return err
	}
	catalog.Update("Metadata", *metaRef)
	catalog.Update("OutputIntents", types.Array{*intentRef})
	return nil
}
