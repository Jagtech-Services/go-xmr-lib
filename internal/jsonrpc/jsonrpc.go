// Package jsonrpc is the JSON-RPC 2.0 client shared by the daemon and wallet
// packages. It reports which stage of a call failed, because for a call that
// moves money the stage decides whether a retry is safe.
package jsonrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// maxResponseBody bounds how much of a response is read.
const maxResponseBody = 256 << 20

// maxErrorBody bounds how much of a non-2xx body is kept for the error text.
const maxErrorBody = 4096

// ErrNoEndpoint is returned when a call is made with no URL configured.
var ErrNoEndpoint = errors.New("no RPC endpoint configured")

// Error is a JSON-RPC error object returned by the server.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// HTTPError is a response with a non-2xx status.
type HTTPError struct {
	Service    string
	Method     string
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: %s returned HTTP %d: %s", e.Service, e.Method, e.StatusCode, e.Body)
}

// TransportError is a failure to obtain a response at all. The request may or
// may not have reached the server.
type TransportError struct{ Err error }

func (e *TransportError) Error() string { return e.Err.Error() }
func (e *TransportError) Unwrap() error { return e.Err }

// ResponseError is a 2xx response whose body could not be read or was not a
// JSON-RPC response. The server received the request and acted on it.
type ResponseError struct{ Err error }

func (e *ResponseError) Error() string { return e.Err.Error() }
func (e *ResponseError) Unwrap() error { return e.Err }

type request struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type envelope struct {
	Error  *Error          `json:"error"`
	Result json.RawMessage `json:"result"`
}

// Call performs one JSON-RPC call and decodes the complete response object
// (not just its result member) into out, which may be nil.
//
// The returned error is a plain error if the request was never sent, a
// *TransportError if no response arrived, an *HTTPError for a non-2xx status,
// a *ResponseError for an unusable 2xx body, or an *Error if the server
// answered with a JSON-RPC error. In the last case out is still filled in.
func Call(ctx context.Context, client *http.Client, service, url, method string, params any, out any) error {
	if url == "" {
		return fmt.Errorf("%s: %s: %w", service, method, ErrNoEndpoint)
	}
	body, err := json.Marshal(request{Jsonrpc: "2.0", ID: "0", Method: method, Params: params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return &TransportError{Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return &HTTPError{Service: service, Method: method, StatusCode: resp.StatusCode, Body: string(snippet)}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return &ResponseError{Err: err}
	}
	if len(raw) > maxResponseBody {
		return &ResponseError{Err: fmt.Errorf("%s: %s response exceeds %d bytes", service, method, maxResponseBody)}
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return &ResponseError{Err: err}
	}
	if env.Error == nil && env.Result == nil {
		return &ResponseError{Err: fmt.Errorf("%s: %s response has neither a result nor an error", service, method)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return &ResponseError{Err: err}
		}
	}
	if env.Error != nil {
		return env.Error
	}
	return nil
}
