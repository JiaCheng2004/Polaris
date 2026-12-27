package endpoint

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/tempfile"
	"github.com/gin-gonic/gin"
)

const notJSON = "Request body must be valid JSON."

// ReadBody returns the request body. The body-limit middleware bounds it.
func ReadBody(c *gin.Context) ([]byte, error) {
	if c.Request.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, Canonical(err, apierror.InvalidRequest("invalid_json", "", notJSON))
	}
	return body, nil
}

// Canonical returns the canonical form of an error: the one that it contains, such as
// that of the body-limit middleware, one that says that the gateway has no room for
// temporary files, or else the other one.
func Canonical(err error, otherwise *apierror.APIError) *apierror.APIError {
	var known *apierror.APIError
	var disk *tempfile.Error
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &disk):
		full := apierror.NewError(http.StatusServiceUnavailable, "internal_error", "temporary_storage_unavailable", "", "The gateway cannot store the content temporarily.")
		full.Upstream = err.Error()
		return full
	default:
		return otherwise
	}
}

// StoreError returns the canonical form of an error from the database, in a call for
// the request of ctx.
func StoreError(ctx context.Context, err error) *apierror.APIError {
	if errors.Is(ctx.Err(), context.Canceled) {
		return apierror.Disconnected(err)
	}
	return Canonical(err, apierror.StoreUnavailable(err))
}

// DecodeJSON reads the request body, one JSON object, into dst.
func DecodeJSON(c *gin.Context, dst any) error {
	body, err := ReadBody(c)
	if err != nil {
		return err
	}
	return DecodeObject(body, dst)
}

// DecodeObject decodes one JSON object into dst. Repeated and unknown fields are
// refused, because ignoring either could give a request another meaning than its
// sender had in mind.
func DecodeObject(body []byte, dst any) error {
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		message := notJSON
		if json.Valid(body) {
			message = "Request body must be a JSON object."
		}
		return apierror.InvalidRequest("invalid_json", "", message)
	}
	if err := jsonstrict.Unmarshal(body, dst); err != nil {
		field, message := ExplainJSON(err)
		return apierror.InvalidRequest("invalid_json", field, message)
	}
	return nil
}

// ExplainJSON says what is wrong with a request body that jsonstrict has refused.
func ExplainJSON(err error) (field, message string) {
	var defect *jsonstrict.Error
	switch {
	case !errors.As(err, &defect) || defect.Problem == jsonstrict.Malformed:
		return "", notJSON
	case defect.Problem == jsonstrict.Excessive:
		return "", "Request body " + defect.Predicate() + "."
	case defect.Path == "":
		return "", notJSON
	default:
		return defect.Path, fmt.Sprintf("Field '%s' %s.", defect.Path, defect.Predicate())
	}
}

// maxFormFieldBytes bounds a text field of a form.
const maxFormFieldBytes = 1 << 20

// ReadForm reads a multipart request. Its parts may be the text fields and the
// files named here, each at most once, in any order. A file is handed to the
// function for its name; the text fields are returned.
func ReadForm(c *gin.Context, fields []string, files map[string]func(*multipart.Part) error) (map[string]string, error) {
	malformed := apierror.InvalidRequest("invalid_multipart", "", "Request body must be valid multipart/form-data.")
	reader, err := c.Request.MultipartReader()
	if err != nil {
		return nil, malformed
	}
	values := make(map[string]string)
	seen := make(map[string]bool)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			// The server notices that the caller hangs up only once the body has
			// been read to its end.
			_, _ = io.Copy(io.Discard, c.Request.Body)
			return values, nil
		}
		if err != nil {
			return nil, Canonical(err, malformed)
		}
		name := part.FormName()
		readFile, isFile := files[name]
		switch {
		case !isFile && !slices.Contains(fields, name):
			return nil, apierror.InvalidRequest("unknown_multipart_field", name, fmt.Sprintf("Form field '%s' is not supported.", name))
		case seen[name]:
			return nil, apierror.InvalidRequest("duplicate_multipart_field", name, fmt.Sprintf("Form field '%s' occurs more than once.", name))
		}
		seen[name] = true
		if isFile {
			err = readFile(part)
		} else {
			values[name], err = formValue(part)
		}
		if err != nil {
			return nil, Canonical(err, malformed)
		}
	}
}

func formValue(part *multipart.Part) (string, error) {
	value, err := io.ReadAll(io.LimitReader(part, maxFormFieldBytes+1))
	if err != nil {
		return "", err
	}
	if len(value) > maxFormFieldBytes {
		return "", apierror.NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "multipart_field_too_large", part.FormName(),
			fmt.Sprintf("Form field '%s' is too large.", part.FormName()))
	}
	return string(value), nil
}

// File is an uploaded file that a handler needs as a whole.
type File struct {
	Name        string
	ContentType string
	Data        []byte
}

// Read is a function for ReadForm that keeps the file in memory.
func (f *File) Read(part *multipart.Part) error {
	data, err := io.ReadAll(part)
	if err != nil {
		return err
	}
	f.Name = part.FileName()
	f.ContentType = cmp.Or(part.Header.Get("Content-Type"), http.DetectContentType(data))
	f.Data = data
	return nil
}

// ParseRouting decodes the form field that carries routing options as JSON.
func ParseRouting(value string) (*modality.RoutingOptions, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var routing modality.RoutingOptions
	if err := jsonstrict.Unmarshal([]byte(value), &routing); err != nil {
		message := "Form field 'routing' must be valid JSON."
		if field, problem := ExplainJSON(err); field != "" {
			message = "Form field 'routing' is invalid. " + problem
		}
		return nil, apierror.InvalidRequest("invalid_routing", "routing", message)
	}
	return &routing, nil
}
