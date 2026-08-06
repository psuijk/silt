package docx

import (
	"archive/zip"
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/psuijk/silt/internal/api"
)

// makeDocx builds a minimal .docx (a zip whose only entry is word/document.xml — all
// convert reads) around the given body XML.
func makeDocx(t *testing.T, bodyXML string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	doc := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:body>` + bodyXML + `</w:body></w:document>`
	if _, err := w.Write([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestApplyConvertsStructure(t *testing.T) {
	body := `
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Statement of Work</w:t></w:r></w:p>
<w:p><w:r><w:t>Plain </w:t></w:r><w:r><w:rPr><w:b/></w:rPr><w:t>bold</w:t></w:r><w:r><w:t> and </w:t></w:r><w:r><w:rPr><w:i/></w:rPr><w:t>italic</w:t></w:r><w:r><w:t>.</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Heading2"/></w:pPr><w:r><w:t>Scope</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/></w:numPr></w:pPr><w:r><w:t>First item</w:t></w:r></w:p>`

	out, err := Transformer{}.Apply(context.Background(), api.RawContent{Bytes: makeDocx(t, body), MIME: DocxMIME, Ext: "docx", Title: "SOW"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Ext != "md" || out.MIME != "text/markdown" {
		t.Fatalf("output type = %q/%q, want md/text/markdown", out.Ext, out.MIME)
	}
	if out.Title != "SOW" {
		t.Fatalf("identity not preserved: title = %q", out.Title)
	}
	got := string(out.Bytes)
	for _, want := range []string{
		"# Statement of Work",
		"Plain **bold** and *italic*.",
		"## Scope",
		"- First item",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown missing %q\n--- got ---\n%s", want, got)
		}
	}
	// Headings must not carry emphasis markers.
	if strings.Contains(got, "# **") {
		t.Fatalf("heading should not be emphasized:\n%s", got)
	}
}

// Non-docx bytes (not a zip) fail the item with a clear error rather than panicking.
func TestApplyRejectsNonDocx(t *testing.T) {
	if _, err := (Transformer{}).Apply(context.Background(), api.RawContent{Bytes: []byte("not a zip")}); err == nil {
		t.Fatal("want error for non-docx input, got nil")
	}
}

// A zip without word/document.xml is not a Word document.
func TestApplyRejectsZipWithoutDocument(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("other.txt")
	_, _ = w.Write([]byte("hi"))
	zw.Close()
	if _, err := (Transformer{}).Apply(context.Background(), api.RawContent{Bytes: buf.Bytes()}); err == nil {
		t.Fatal("want error for a zip without word/document.xml, got nil")
	}
}
