package googlevertex

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestReadOperation(t *testing.T) {
	content := bytes.Repeat([]byte{0xfb, 0xff, 0xbf, 0x00, 'x'}, 40<<10) // more than any buffer; contains slashes
	encoded := base64.StdEncoding.EncodeToString(content)
	for name, document := range map[string]string{
		"state first":     `{"name":"job","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"` + encoded + `"}]}}`,
		"video first":     `{"response":{"videos":[{"bytesBase64Encoded":"` + encoded + `","mimeType":"video/webm"}]},"done":true,"name":"job"}`,
		"whitespace":      "{ \"name\" : \"job\",\n\"done\" : true, \"response\" : { \"videos\" : [ {\"mimeType\":\"video/webm\", \"bytesBase64Encoded\" \t:\r\n \"" + encoded + "\" } ] } }\n",
		"escaped slashes": `{"name":"job","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"` + strings.ReplaceAll(encoded, "/", `\/`) + `"}]}}`,
		"escaped special": `{"name":"job","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"` + strings.NewReplacer("+", `\u002b`, "=", `\u003d`).Replace(encoded) + `"}]}}`,
		"line breaks":     `{"name":"job","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"` + encoded[:76] + `\r\n` + encoded[76:] + `"}]}}`,
		"misleading text": `{"note":"\\\"bytesBase64Encoded\":\"","other":["bytesBase64Encoded","AAAA"],"name":"job","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"` + encoded + `"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			for reading, source := range map[string]io.Reader{
				"at once":      strings.NewReader(document),
				"in fragments": iotest.HalfReader(strings.NewReader(document)),
			} {
				var video bytes.Buffer
				got, err := readOperation(source, &video)
				if err != nil {
					t.Fatalf("%s: %v", reading, err)
				}
				if got.Name != "job" || !got.Done || got.mediaType() != "video/webm" || !bytes.Equal(video.Bytes(), content) {
					t.Fatalf("%s: operation = %+v, %d bytes of video", reading, got, video.Len())
				}
			}
			got, err := readOperation(strings.NewReader(document), nil)
			if err != nil || got.Name != "job" || got.status().Status != "completed" {
				t.Fatalf("state only: operation = %+v, error = %v", got, err)
			}
		})
	}
}

func TestStateIsReadWithoutTheVideo(t *testing.T) {
	start := `{"name":"job","done":true,"response":{"raiMediaFilteredCount":0,"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"`
	unwanted := errors.New("the video was requested")
	got, err := readOperation(io.MultiReader(strings.NewReader(start), iotest.ErrReader(unwanted)), nil)
	if err != nil || got.Name != "job" || got.status().Status != "completed" || got.mediaType() != "video/webm" {
		t.Fatalf("operation = %+v, error = %v", got, err)
	}
}

func TestInvalidOperations(t *testing.T) {
	video := func(content string) string {
		return `{"name":"job","done":true,"response":{"videos":[{"bytesBase64Encoded":"` + content + `"}]}}`
	}
	for name, test := range map[string]struct{ document, code string }{
		"empty":                  {"", "provider_invalid_response"},
		"not JSON":               {"<html>", "provider_invalid_response"},
		"not an object":          {"[]", "provider_invalid_response"},
		"trailing comma":         {`{"name":"job","ignored":[1,]}`, "provider_invalid_response"},
		"trailing data":          {`{"name":"job"}{}`, "provider_invalid_response"},
		"repeated member":        {`{"name":"job","name":"other"}`, "provider_invalid_response"},
		"repeated nested member": {`{"name":"job","ignored":{"value":1,"value":2}}`, "provider_invalid_response"},
		"cut within a string":    {`{"name":"jo`, "provider_invalid_response"},
		"cut within the video":   {strings.TrimSuffix(video("AAAA"), `AA"}]}}`), "provider_invalid_response"},
		"cut within an escape":   {`{"bytesBase64Encoded":"\u00`, "provider_invalid_response"},
		"cut after the video":    {strings.TrimSuffix(video("AAAA"), `}}`), "provider_invalid_response"},
		"not base64":             {video("AAAA!"), "provider_invalid_response"},
		"wrong padding":          {video("AAAAA"), "provider_invalid_response"},
		"unexpected escape":      {video(`AAA\t`), "provider_invalid_response"},
		"escaped non-ASCII":      {video(`AAA\u4e2d`), "provider_invalid_response"},
		"oversized document":     {`{"name":"` + strings.Repeat("a", maxOperationBytes) + `"}`, "provider_response_too_large"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readOperation(strings.NewReader(test.document), io.Discard)
			if got := apierror.From(err); err == nil || got.Code != test.code {
				t.Fatalf("readOperation() error = %v", err)
			}
		})
	}
	t.Run("interrupted", func(t *testing.T) {
		for _, document := range []string{`{"name":`, strings.TrimSuffix(video("AAAA"), `"}]}}`)} {
			_, err := readOperation(io.MultiReader(strings.NewReader(document), iotest.ErrReader(errors.New("connection reset"))), io.Discard)
			if got := apierror.From(err); got.Class() != apierror.ClassTransient || got.Code == "provider_invalid_response" {
				t.Fatalf("readOperation() error = %v", err)
			}
		}
	})
	t.Run("oversized video", func(t *testing.T) {
		for content, want := range map[string]string{"AAAA": "", "AAAAAA==": "provider_response_too_large"} {
			reader := operationReader{source: bufio.NewReader(strings.NewReader(content + `"`)), maxVideoBytes: 3}
			if err := reader.decodeVideo(io.Discard); (want == "") != (err == nil) || err != nil && apierror.From(err).Code != want {
				t.Fatalf("decodeVideo(%q) error = %v", content, err)
			}
		}
	})
}

func TestOperationStatus(t *testing.T) {
	for name, test := range map[string]struct {
		document string
		want     modality.VideoStatus
	}{
		"running": {`{"name":"job"}`, modality.VideoStatus{Status: "processing"}},
		"completed": {
			`{"name":"job","done":true,"response":{"videos":[{}]}}`,
			modality.VideoStatus{Status: "completed", Result: &modality.VideoResult{ContentType: "video/mp4"}},
		},
		"filtered": {
			`{"name":"job","done":true,"response":{"raiMediaFilteredCount":1,"raiMediaFilteredReasons":["Sensitive words. Support codes: 89371032"]}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{
				Type: "invalid_request_error", Code: "content_filter",
				Message: "Google withheld the video because of its usage policies. Sensitive words. Support codes: 89371032",
			}},
		},
		"refused": {
			`{"name":"job","done":true,"error":{"code":3,"message":"The prompt is too long."}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "invalid_request_error", Code: "invalid_argument", Message: "The prompt is too long."}},
		},
		"failed": {
			`{"name":"job","done":true,"error":{"code":13,"message":"stack trace"}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "provider_server_error", Message: "Google Vertex failed to process the request."}},
		},
		"without a video": {
			`{"name":"job","done":true,"response":{}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "video_generation_failed", Message: "Google Vertex finished the job without a video."}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			fetched, err := readOperation(strings.NewReader(test.document), nil)
			if err != nil {
				t.Fatal(err)
			}
			test.want.JobID = "job"
			if got := fetched.status(); !reflect.DeepEqual(got, &test.want) {
				t.Fatalf("status = %+v, error %+v", got, got.Error)
			}
		})
	}
}

// Taking the video out while reading must not change what a JSON decoder would
// have understood.
func FuzzReadOperation(f *testing.F) {
	f.Add([]byte(`{"name":"job","done":true,"response":{"videos":[{"mimeType":"video/mp4","bytesBase64Encoded":"AAAA"}]}}`))
	f.Add([]byte(`{"bytesBase64Encoded":"+\/8\u003d","a":"\\\"","b":["bytesBase64Encoded",":\""]}`))
	f.Add([]byte(`{"response":{"videos":[{"bytesBase64Encoded":null}]},"error":{"code":13}}`))
	f.Fuzz(func(t *testing.T, document []byte) {
		var video bytes.Buffer
		got, err := readOperation(bytes.NewReader(document), &video)
		state, stateErr := readOperation(bytes.NewReader(document), nil)
		if err != nil {
			return
		}
		if stateErr != nil {
			t.Fatalf("the state cannot be read without the video: %v", stateErr)
		}
		if state.Name != got.Name && got.Done && got.Name != "" {
			t.Fatalf("name = %q without the video and %q with it", state.Name, got.Name)
		}
		want := new(operation)
		if err := json.Unmarshal(document, want); err != nil {
			t.Fatalf("an invalid document was accepted: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("operation = %+v, want %+v", got, want)
		}
	})
}
