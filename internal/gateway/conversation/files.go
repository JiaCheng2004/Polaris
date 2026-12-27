package conversation

import (
	"cmp"
	"context"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
)

// fileDelivery brings the files of a request into the form that a provider accepts.
type fileDelivery struct {
	store   files.ResolverStore
	project string // whose uploaded files the request can use
}

// deliver returns the request with its files prepared for a model. That can upload
// one to the provider, which costs nothing.
func (d fileDelivery) deliver(ctx context.Context, snapshot *gwruntime.Snapshot, request *modality.ChatRequest, model provider.Model) (*modality.ChatRequest, error) {
	if !hasAttachments(request) {
		return request, nil
	}
	resolver := files.Resolver{
		Store:    d.store,
		Registry: snapshot.Registry,
		Config:   snapshot.Config.Files,
		BeforeMaterialize: func() error {
			return endpoint.Admit(snapshot.Registry, model.ID, endpoint.Selection{Operation: manifest.OperationFileMaterialize})
		},
	}
	delivered := cloneRequest(request)
	for i := range delivered.Messages {
		parts := delivered.Messages[i].Content.Parts
		for j, part := range parts {
			attachment := part.Attachment()
			if attachment == nil {
				continue
			}
			file, err := resolver.Resolve(ctx, attachment, d.project, model.Provider, model.ID)
			if err != nil {
				return nil, err
			}
			parts[j] = filePart(part.Type, file)
		}
	}
	return delivered, nil
}

func hasAttachments(request *modality.ChatRequest) bool {
	for _, message := range request.Messages {
		for _, part := range message.Content.Parts {
			if part.Attachment() != nil {
				return true
			}
		}
	}
	return false
}

// filePart returns the content part for a prepared file. An image becomes the part
// for images, which every provider with vision reads, unless the provider has it as
// a file already.
func filePart(kind string, file *modality.FilePart) modality.ContentPart {
	if file.FileID == "" && strings.HasPrefix(strings.ToLower(file.MimeType), "image/") {
		address := cmp.Or(file.URL, files.DataURI(file.MimeType, file.Data))
		return modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: address}}
	}
	if kind == "document" {
		return modality.ContentPart{Type: kind, Document: file}
	}
	return modality.ContentPart{Type: kind, File: file}
}
