package multipartstream

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// Post uploads body and decodes the provider's JSON answer into out.
func Post(ctx context.Context, client *transport.Client, path string, body *Body, maxResponseBytes int64, out any, validate func() error, mods ...transport.ReqOption) error {
	resp, err := send(ctx, client, path, body, mods)
	if err != nil {
		return err
	}
	return client.ReadJSON(resp, maxResponseBytes, out, validate)
}

// send returns the provider's response whatever its status. The caller must close
// it. When several things go wrong at once it reports the cause: a source that
// could not be read, before a provider that refused the upload without reading all
// of it.
func send(ctx context.Context, client *transport.Client, path string, body *Body, mods []transport.ReqOption) (*http.Response, error) {
	request := transport.Request{
		Method:        http.MethodPost,
		Path:          path,
		BodyReader:    body,
		ContentLength: body.ContentLength(),
		ContentType:   body.ContentType(),
		Accept:        "application/json",
		Streaming:     true,
	}
	for _, mod := range mods {
		mod(&request)
	}

	resp, requestErr := client.Do(ctx, request)
	uploadErr := body.Wait()
	abandoned := errors.Is(uploadErr, io.ErrClosedPipe)
	switch {
	case uploadErr != nil && !abandoned:
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, uploadErr
	case requestErr != nil:
		return nil, requestErr
	case abandoned && resp.StatusCode < http.StatusBadRequest:
		_ = resp.Body.Close()
		return nil, normalizeError(&IncompleteError{})
	}
	return resp, nil
}
