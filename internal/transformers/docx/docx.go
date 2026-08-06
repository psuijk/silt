// Package docx is the built-in docx→markdown transformer (§4.2). It converts an
// uploaded Word document's bytes to markdown on the way into raw/, so downstream
// ingestion sees text, not a binary blob. It is deterministic and NON-interpretive:
// it maps Word structure to markdown (headings, bold/italic, list bullets, paragraphs)
// and never summarizes. Features it doesn't model (tables, images, exact list
// numbering) degrade to their text content rather than failing the item.
//
// It is a NATIVE built-in silt ships so users don't have to supply their own; the
// transformer seam stays open for custom/exec transforms when a use case needs one.
package docx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"github.com/psuijk/silt/internal/api"
)

const name = "docx_to_md"

// DocxMIME is the mime of the Word files this transformer converts — exported so the
// composition root can wire it as the default transform for docx content.
const DocxMIME = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

// Transformer implements api.Transformer for Word documents.
type Transformer struct{}

var _ api.Transformer = Transformer{}

// Name is the registry key (a source's `transform:` value).
func (Transformer) Name() string { return name }

// Apply converts the fetched .docx bytes to markdown, keeping the item's identity
// (SourceID/Title/OccurredAt/Metadata) and re-typing the output as markdown so it lands
// as a .md file in raw/.
func (Transformer) Apply(_ context.Context, fetched api.RawContent) (api.RawContent, error) {
	md, err := convert(fetched.Bytes)
	if err != nil {
		return api.RawContent{}, err
	}
	out := fetched
	out.Bytes = []byte(md)
	out.MIME = "text/markdown"
	out.Ext = "md"
	return out, nil
}

// --- OOXML (WordprocessingML) model — just the parts we render ---

// A .docx is a zip; word/document.xml holds the body. Field tags use local names, which
// Go matches regardless of the `w:` namespace prefix.
type xmlDocument struct {
	Body struct {
		Paras []xmlPara `xml:"p"`
	} `xml:"body"`
}

type xmlPara struct {
	PPr  *xmlPPr  `xml:"pPr"`
	Runs []xmlRun `xml:"r"`
}

type xmlPPr struct {
	Style *xmlVal  `xml:"pStyle"`
	NumPr *xmlNode `xml:"numPr"`
}

type xmlRun struct {
	RPr   *xmlRPr  `xml:"rPr"`
	Texts []string `xml:"t"`
}

type xmlRPr struct {
	Bold   *xmlToggle `xml:"b"`
	Italic *xmlToggle `xml:"i"`
}

type xmlVal struct {
	Val string `xml:"val,attr"`
}

type xmlToggle struct {
	Val string `xml:"val,attr"` // absent → on; "false"/"0" → off
}

type xmlNode struct{}

// convert unzips a .docx, reads word/document.xml, and renders it as markdown.
func convert(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("docx_to_md: not a valid .docx (zip): %w", err)
	}
	var docXML []byte
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				return "", fmt.Errorf("docx_to_md: open document.xml: %w", err)
			}
			docXML, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", fmt.Errorf("docx_to_md: read document.xml: %w", err)
			}
			break
		}
	}
	if docXML == nil {
		return "", fmt.Errorf("docx_to_md: no word/document.xml (not a Word document?)")
	}

	var doc xmlDocument
	if err := xml.Unmarshal(docXML, &doc); err != nil {
		return "", fmt.Errorf("docx_to_md: parse document.xml: %w", err)
	}

	var b strings.Builder
	for _, p := range doc.Body.Paras {
		b.WriteString(renderPara(p))
		b.WriteString("\n\n") // blank line between block elements
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// renderPara renders one paragraph: a heading/list prefix plus its runs (with inline
// emphasis, except inside headings where it would be redundant).
func renderPara(p xmlPara) string {
	prefix, heading := paraPrefix(p)
	var sb strings.Builder
	for _, r := range p.Runs {
		txt := strings.Join(r.Texts, "")
		if txt == "" {
			continue
		}
		if !heading && r.RPr != nil {
			switch bold, ital := on(r.RPr.Bold), on(r.RPr.Italic); {
			case bold && ital:
				txt = "***" + txt + "***"
			case bold:
				txt = "**" + txt + "**"
			case ital:
				txt = "*" + txt + "*"
			}
		}
		sb.WriteString(txt)
	}
	return prefix + sb.String()
}

// paraPrefix maps a paragraph's style/numbering to a markdown prefix; heading reports
// whether it's a heading (so runs skip emphasis markers).
func paraPrefix(p xmlPara) (prefix string, heading bool) {
	if p.PPr == nil {
		return "", false
	}
	if p.PPr.Style != nil {
		if h := headingPrefix(p.PPr.Style.Val); h != "" {
			return h, true
		}
	}
	if p.PPr.NumPr != nil {
		return "- ", false // list item (exact numbering needs numbering.xml; bullet is a fine default)
	}
	return "", false
}

func headingPrefix(style string) string {
	switch style {
	case "Title", "Heading1":
		return "# "
	case "Heading2":
		return "## "
	case "Heading3":
		return "### "
	case "Heading4":
		return "#### "
	case "Heading5":
		return "##### "
	case "Heading6":
		return "###### "
	default:
		return ""
	}
}

// on reports whether a Word toggle property is enabled: present with no (or a truthy)
// val is on; an explicit "false"/"0" is off.
func on(t *xmlToggle) bool {
	return t != nil && t.Val != "false" && t.Val != "0"
}
