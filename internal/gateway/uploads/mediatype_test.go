package uploads

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
)

const (
	docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	pptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

func archive(t *testing.T, parts ...string) string {
	t.Helper()
	var packed bytes.Buffer
	writer := zip.NewWriter(&packed)
	for _, name := range parts {
		if _, err := writer.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.String()
}

func TestMediaType(t *testing.T) {
	const (
		png   = "\x89PNG\r\n\x1a\nrest"
		wave  = "RIFF\x24\x00\x00\x00WAVEfmt "
		ogg   = "OggS\x00\x02rest"
		webm  = "\x1A\x45\xDF\xA3rest"
		mp4   = "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"
		m4a   = "\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00M4A mp42"
		raw   = "\xFF\xFB\x90\x64\x00\x00\x00\x00"
		xml   = `<?xml version="1.0"?><note/>`
		svg   = `<?xml version="1.0"?><!-- drawn by hand --><SVG xmlns="http://www.w3.org/2000/svg"/>`
		html  = "<h1>Title</h1>\n\nText"
		plain = "print('hello')"
	)
	word := archive(t, "[Content_Types].xml", "_rels/.rels", "word/document.xml")
	sheet := archive(t, "/[Content_Types].xml", "/xl/workbook.xml")
	slides := archive(t, "[Content_Types].xml", "ppt/presentation.xml")
	other := archive(t, "word/document.xml")
	everything := []string{"*/*"}
	for name, test := range map[string]struct {
		content, declared, name, served string
		allowed                         []string // nil = default
		want                            string   // "" = refused
	}{
		// What the caller declares, if the content can be that.
		"same":                      {content: png, declared: "image/png", want: "image/png"},
		"parameters and case":       {content: plain, declared: "Text/CSV; charset=utf-8", want: "text/csv"},
		"wrong parameters":          {content: plain, declared: "text/csv; charset", want: "text/csv"},
		"another image":             {content: png, declared: "image/jpeg"},
		"text as an image":          {content: plain, declared: "image/png"},
		"unknown content, as PNG":   {content: raw, declared: "image/png"},
		"unknown content, as PDF":   {content: raw, declared: "application/pdf"},
		"image as text":             {content: png, declared: "text/plain"},
		"wave":                      {content: wave, declared: "audio/wav", want: "audio/wav"},
		"wave, by its old name":     {content: wave, declared: "audio/x-wav", want: "audio/wav"},
		"JPEG, by a wrong name":     {content: "\xFF\xD8\xFF\xE0rest", declared: "image/jpg", want: "image/jpeg"},
		"ogg":                       {content: ogg, declared: "audio/ogg", want: "audio/ogg"},
		"ogg as wave":               {content: ogg, declared: "audio/wav"},
		"webm sound":                {content: webm, declared: "audio/webm;codecs=opus", want: "audio/webm"},
		"MP4 sound":                 {content: mp4, declared: "audio/mp4", want: "audio/mp4"},
		"M4A":                       {content: m4a, declared: "audio/x-m4a", want: "audio/mp4"},
		"MP3 without tag":           {content: raw, declared: "audio/mpeg", want: "audio/mpeg"},
		"MP3 with tag":              {content: "ID3\x04rest", declared: "audio/mp3", want: "audio/mpeg"},
		"FLAC with tag":             {content: "ID3\x04rest", declared: "audio/flac", want: "audio/flac"},
		"XML":                       {content: xml, declared: "application/xml", want: "application/xml"},
		"XML of some kind":          {content: xml, declared: "application/atom+xml", allowed: everything, want: "application/atom+xml"},
		"SVG":                       {content: svg, declared: "image/svg+xml", want: "image/svg+xml"},
		"SVG without a drawing":     {content: xml, declared: "image/svg+xml"},
		"SVG inside of an image":    {content: png + svg, declared: "image/svg+xml"},
		"Markdown with HTML":        {content: html, declared: "text/markdown", want: "text/markdown"},
		"source code":               {content: plain, declared: "text/x-python", want: "text/x-python"},
		"JSON":                      {content: `{"a":1}`, declared: "application/json", want: "application/json"},
		"script":                    {content: plain, declared: "application/x-sh", allowed: everything, want: "application/x-sh"},
		"text as sound":             {content: plain, declared: "audio/mpeg"},
		"mail":                      {content: "From: a@example.com\n\nHi", declared: "message/rfc822", allowed: everything, want: "message/rfc822"},
		"Word":                      {content: word, declared: docx, want: docx},
		"Word as Excel":             {content: word, declared: xlsx},
		"Word as an archive":        {content: word, declared: "application/x-zip-compressed", want: docx},
		"archive as Word":           {content: other, declared: docx},
		"text as Word":              {content: plain, declared: docx},
		"archive":                   {content: other, declared: "application/zip", allowed: everything, want: "application/zip"},
		"text as an archive":        {content: plain, declared: "application/zip", allowed: everything},
		"book":                      {content: other, declared: "application/epub+zip", allowed: everything, want: "application/epub+zip"},
		"archive as an image":       {content: other, declared: "image/x-foo", allowed: everything},
		"not a type":                {content: plain, declared: "text"},
		"not a type either":         {content: plain, declared: "a/b/c", allowed: everything},
		"declared but not allowed":  {content: plain, declared: "application/x-sh"},
		"allowed by its other name": {content: wave, declared: "audio/wav", allowed: []string{" Audio/X-Wav "}, want: "audio/wav"},
		"only another is allowed":   {content: plain, declared: "text/csv", allowed: []string{"text/plain", "texts/*"}},

		// What the origin, the name or the content say.
		"PDF":                       {content: "%PDF-1.7\nrest", want: "application/pdf"},
		"Excel":                     {content: sheet, declared: "application/octet-stream", want: xlsx},
		"PowerPoint":                {content: slides, name: "slides", want: pptx},
		"nothing in particular":     {content: plain, declared: "binary/octet-stream", want: "text/plain"},
		"wave, undeclared":          {content: wave, want: "audio/wav"},
		"text":                      {content: plain, want: "text/plain"},
		"text by name":              {content: plain, name: "a.b.CSV", want: "text/csv"},
		"HTML by name":              {content: html, name: "readme.md", want: "text/markdown"},
		"SVG by name":               {content: svg, name: "logo.svg", want: "image/svg+xml"},
		"no SVG by name":            {content: plain, name: "logo.svg", want: "text/plain"},
		"M4A by name":               {content: m4a, name: "talk.m4a", want: "audio/mp4"},
		"PNG with a wrong name":     {content: png, name: "photo.txt", want: "image/png"},
		"FLAC by name":              {content: "fLaC\x00rest", name: "song.flac", want: "audio/flac"},
		"by the origin":             {content: plain, served: "text/csv; charset=utf-8", want: "text/csv"},
		"origin over name":          {content: plain, served: "text/csv", name: "file.txt", want: "text/csv"},
		"wrong origin":              {content: plain, served: "application/pdf", name: "file.md", want: "text/markdown"},
		"nonsense from the origin":  {content: plain, served: "text", want: "text/plain"},
		"unknown":                   {content: raw, allowed: everything, want: "application/octet-stream"},
		"unknown, by default":       {content: raw},
		"empty archive, undeclared": {content: archive(t), allowed: everything, want: "application/octet-stream"},
	} {
		t.Run(name, func(t *testing.T) {
			content, err := stage(strings.NewReader(test.content), "file", limits{total: 1 << 20, inline: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			got, err := mediaType(&source{content: content, name: test.name, mediaType: test.declared, served: test.served}, config.EffectiveAllowedMime(test.allowed))
			if test.want == "" {
				if refusal := apierror.From(err); refusal.Code != "unsupported_mime" || refusal.Status != 415 || refusal.Param != "mime_type" {
					t.Fatalf("mediaType() = %q, %v; want a refusal", got, err)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("mediaType() = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}

func TestHugeArchiveDirectory(t *testing.T) {
	parts := make([]string, 60_000)
	for i := range parts {
		parts[i] = fmt.Sprintf("%0100d", i)
	}
	packed := archive(t, append([]string{"[Content_Types].xml", "word/document.xml"}, parts...)...)
	content, err := stage(strings.NewReader(packed), "file", limits{total: 1 << 30, inline: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if got := officeType(content.reader()); got != zipType {
		t.Fatalf("officeType() = %q", got)
	}
	// The part has to be found among some thousand others, which large documents have.
	packed = archive(t, append(append([]string{"[Content_Types].xml"}, parts[:20_000]...), "word/document.xml")...)
	if content, err = stage(strings.NewReader(packed), "file", limits{total: 1 << 30, inline: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	if got := officeType(content.reader()); got != docx {
		t.Fatalf("officeType() = %q", got)
	}
}
