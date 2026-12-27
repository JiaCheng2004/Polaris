package uploads

import (
	"archive/zip"
	"bytes"
	"cmp"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
)

const (
	unknownType = "application/octet-stream"
	zipType     = "application/zip"
	svgType     = "image/svg+xml"

	// headBytes is how much of the content is searched for signs of its type.
	headBytes = 64 << 10
	// maxDirectoryBytes limits how much of an archive is read. An Office document
	// needs far less, but an archive can have millions of entries, and listing them
	// takes much more memory than the file itself.
	maxDirectoryBytes = 4 << 20
)

// officeTypes names the part that each kind of Office document has.
var officeTypes = map[string]string{
	"word/document.xml":    "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xl/workbook.xml":      "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"ppt/presentation.xml": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

// recognizable lists the types whose content is always recognized. What does not look
// like one of them is something else.
var recognizable = []string{
	"application/pdf", zipType, "application/gzip", "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp",
	officeTypes["word/document.xml"], officeTypes["xl/workbook.xml"], officeTypes["ppt/presentation.xml"],
}

// containers lists, for types that are recognized by their beginning, which others
// begin in the same way.
var containers = map[string][]string{
	"audio/mpeg":      {"audio/aac", "audio/flac"},
	"application/ogg": {"audio/ogg", "audio/opus", "video/ogg"},
	"video/mp4":       {"audio/mp4", "audio/aac", "video/quicktime", "video/x-m4v"},
	"video/webm":      {"audio/webm", "audio/matroska", "video/matroska", "audio/x-matroska", "video/x-matroska"},
}

// synonyms maps other names for a type, which callers and net/http use, to the one
// that providers know.
var synonyms = map[string]string{
	"application/x-gzip":           "application/gzip",
	"application/x-zip":            zipType,
	"application/x-zip-compressed": zipType,
	"audio/m4a":                    "audio/mp4",
	"audio/mp3":                    "audio/mpeg",
	"audio/vnd.wave":               "audio/wav",
	"audio/wave":                   "audio/wav",
	"audio/x-aac":                  "audio/aac",
	"audio/x-aiff":                 "audio/aiff",
	"audio/x-flac":                 "audio/flac",
	"audio/x-m4a":                  "audio/mp4",
	"audio/x-mp3":                  "audio/mpeg",
	"audio/x-mpeg":                 "audio/mpeg",
	"audio/x-pn-wav":               "audio/wav",
	"audio/x-wav":                  "audio/wav",
	"image/jpg":                    "image/jpeg",
	"image/pjpeg":                  "image/jpeg",
	"image/x-ms-bmp":               "image/bmp",
}

// extensions tells apart types that cannot be told apart, or not be recognized, by
// their content.
var extensions = map[string]string{
	".aac": "audio/aac", ".flac": "audio/flac", ".m4a": "audio/mp4", ".mp3": "audio/mpeg",
	".oga": "audio/ogg", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".weba": "audio/webm",
	".avif": "image/avif", ".heic": "image/heic", ".heif": "image/heif", ".svg": svgType,
	".tif": "image/tiff", ".tiff": "image/tiff", ".mov": "video/quicktime",
	".csv": "text/csv", ".htm": "text/html", ".html": "text/html", ".markdown": "text/markdown", ".md": "text/markdown",
	".tsv": "text/tab-separated-values", ".txt": "text/plain",
	".json": "application/json", ".xml": "application/xml", ".yaml": "application/yaml", ".yml": "application/yaml",
}

// mediaType returns the type of an upload: the one that the caller declares, if the
// content can be of that type. Without one it is what the origin or the name of the
// file suggest, or else what the content looks like.
func mediaType(from *source, allowed []string) (string, error) {
	declared, err := essence(from.mediaType)
	if err != nil {
		return "", unsupportedType("Field 'mime_type' must be a media type such as application/pdf.")
	}
	content := sample{head: make([]byte, min(from.content.size, headBytes))}
	if _, err := io.ReadFull(from.content.reader(), content.head); err != nil {
		return "", endpoint.Canonical(err, apierror.From(err))
	}
	content.detected, _ = essence(http.DetectContentType(content.head))
	if content.detected == zipType {
		content.detected = officeType(from.content.reader())
	}

	kind := declared
	switch {
	case declared == "" || declared == zipType && content.inZip():
		served, _ := essence(from.served)
		kind = content.detected
		for _, guess := range []string{extensions[strings.ToLower(path.Ext(from.name))], served} {
			if guess != "" && content.canBe(guess) {
				kind = guess
			}
		}
		kind = cmp.Or(kind, unknownType)
	case !content.canBe(declared):
		return "", unsupportedType("Declared content type does not match detected file content.")
	}
	if !slices.ContainsFunc(allowed, func(pattern string) bool { return matches(pattern, kind) }) {
		return "", unsupportedType("File MIME type is not allowed.")
	}
	return kind, nil
}

func unsupportedType(message string) error {
	return apierror.NewError(http.StatusUnsupportedMediaType, "invalid_request_error", "unsupported_mime", "mime_type", message)
}

// essence returns the usual name of a media type without its parameters. It is empty
// if the value says nothing about the content.
func essence(value string) (string, error) {
	if value = strings.TrimSpace(value); value == "" {
		return "", nil
	}
	kind, _, err := mime.ParseMediaType(value)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) || strings.Count(kind, "/") != 1 {
		return "", errors.New("not a media type")
	}
	if kind == unknownType || kind == "binary/octet-stream" {
		return "", nil
	}
	return cmp.Or(synonyms[kind], kind), nil
}

// matches reports whether an operator allows a type with a pattern such as image/*.
func matches(pattern, kind string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if family, ok := strings.CutSuffix(pattern, "*"); ok {
		return pattern == "*/*" || strings.HasPrefix(kind, family)
	}
	return cmp.Or(synonyms[pattern], pattern) == kind
}

// sample is what is known about the content of a file.
type sample struct {
	head     []byte
	detected string // what it looks like, or ""
}

func (s sample) inZip() bool {
	return s.detected == zipType || strings.HasPrefix(s.detected, "application/vnd.openxmlformats-officedocument.")
}

// canBe reports whether the content can be of a type.
func (s sample) canBe(kind string) bool {
	family, _, _ := strings.Cut(kind, "/")
	switch {
	case kind == s.detected:
		return true
	case kind == svgType:
		return strings.HasPrefix(s.detected, "text/") && bytes.Contains(bytes.ToLower(s.head), []byte("<svg"))
	case slices.Contains(recognizable, kind):
		return false
	case s.detected == "":
		return true
	case strings.HasPrefix(s.detected, "text/"):
		return !slices.Contains([]string{"audio", "font", "image", "video"}, family)
	case s.inZip():
		return family == "application"
	default:
		return slices.Contains(containers[s.detected], kind)
	}
}

// officeType returns the type of an Office document, or that of any other archive.
func officeType(content *io.SectionReader) string {
	archive, err := zip.NewReader(&directoryReader{content, maxDirectoryBytes}, content.Size())
	if err != nil {
		return zipType
	}
	kind, isPackage := zipType, false
	for _, part := range archive.File {
		name := strings.TrimPrefix(part.Name, "/")
		isPackage = isPackage || name == "[Content_Types].xml"
		kind = cmp.Or(officeTypes[name], kind)
	}
	if !isPackage {
		return zipType
	}
	return kind
}

// directoryReader fails when more than the rest has been read.
type directoryReader struct {
	io.ReaderAt
	rest int
}

func (r *directoryReader) ReadAt(p []byte, offset int64) (int, error) {
	if r.rest -= len(p); r.rest < 0 {
		return 0, errors.New("the directory of the archive is too large")
	}
	return r.ReaderAt.ReadAt(p, offset)
}
