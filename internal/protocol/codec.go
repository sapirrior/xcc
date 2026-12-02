package protocol

import (
	"net/http"

	"duet/internal/ir"
)

// Route defines an HTTP path and method handled by an InboundCodec.
type Route struct {
	Method  string
	Pattern string
}

// InboundCodec decodes incoming client HTTP requests into IR and encodes IR responses/streams back to the client.
type InboundCodec interface {
	Name() string
	DecodeRequest(r *http.Request, body []byte) (*ir.Request, error)
	EncodeResponse(resp *ir.Response) ([]byte, int, error)
	EncodeStreamEvent(ev *ir.StreamEvent) [][]byte
	EncodeError(status int, message string) []byte
	EncodeModelsList(models []ModelInfo) ([]byte, error)
}

// OutboundCodec encodes IR requests into upstream HTTP requests and decodes upstream responses/streams into IR.
type OutboundCodec interface {
	Name() string
	EndpointPath(baseURL string, req *ir.Request) string
	ModelsPath(baseURL string) string
	ApplyAuth(h http.Header, apiKey string, req *ir.Request)
	EncodeRequest(req *ir.Request) ([]byte, error)
	DecodeResponse(body []byte, fallbackModel string) (*ir.Response, error)
	DecodeModelsList(body []byte) ([]ModelInfo, error)
	NewStreamDecoder(fallbackModel string) StreamDecoder
}

// ModelInfo is the canonical model descriptor for /v1/models translation.
type ModelInfo struct {
	ID          string
	DisplayName string
}

// StreamDecoder incrementally parses upstream SSE lines/data into canonical StreamEvents.
type StreamDecoder interface {
	Feed(data string) ([]*ir.StreamEvent, error)
	Done() []*ir.StreamEvent
}
