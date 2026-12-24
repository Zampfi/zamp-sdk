package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// maxResponseBytes is the largest answer read (64 MiB): a larger one is refused, so that one
// runaway result cannot take the process's memory.
var maxResponseBytes int64 = 64 << 20

// httpClient is shared by every call. No proxy from the environment: the Python SDK's aiohttp
// session does not read one either.
var httpClient = &http.Client{CheckRedirect: checkRedirect, Transport: &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:   true,
	MaxIdleConnsPerHost: 8,
	// A kept connection is used again only within a second. Servers and proxies keep an idle
	// connection for several seconds at the least, so a request never goes out on one that the
	// other side has just closed: it would fail with no way to tell whether it ran, and a POST
	// cannot be sent twice.
	IdleConnTimeout:     time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
}}

// checkRedirect follows a redirect as net/http does (at most 10), but the token goes only to the
// origin it was sent to: another scheme, host or port gets the request without it, as in the
// Python SDK's HTTP client. net/http alone would send it on to another port or a subdomain.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if first := via[0].URL; req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		req.Header.Del(constants.HeaderAuthorization)
	}
	return nil
}

type client struct {
	baseURL string
	header  http.Header
}

// do makes one request and reads its answer: a non-2xx status, or a 2xx body whose "error" is not
// null, is an HttpClientError; a body with "data" (and no error) reads as {"payload": data}.
func (c *client) do(ctx context.Context, method, route string, payload any, timeout time.Duration) (map[string]json.RawMessage, error) {
	url := c.baseURL + "/" + strings.TrimLeft(route, "/")
	var reader io.Reader
	if payload != nil {
		text, err := pyjson.Dumps(payload)
		if err != nil {
			return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), Err: err, stage: ErrValidation}
		}
		reader = strings.NewReader(text)
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, requestTimeout(timeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		stage := ErrValidation // the base URL is at fault, and nothing was sent
		if method == http.MethodGet {
			stage = ErrInvalidResponse // the POST went to that base URL: it is the id the platform gave
		}
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), Err: err, stage: stage}
	}
	req.Header = c.header.Clone()
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	status, data, err := send(req)
	switch {
	case err == nil:
	case caller.Err() != nil:
		return nil, caller.Err() // the caller stopped the call: its own error, not a failed call
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		// aiohttp raises a bare TimeoutError, whose text is empty.
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Request timed out: ", Err: err, stage: ErrRequestFailed}
	default:
		// No status: an answer that could not be read is a network error and is not retried,
		// whatever its status line said (Python's client never sees that status).
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Network error: " + err.Error(), Err: err, stage: ErrRequestFailed}
	}
	if int64(len(data)) > maxResponseBytes {
		return nil, &HttpClientError{Kind: KindHttpClientError, StatusCode: status, stage: ErrInvalidResponse,
			Message: fmt.Sprintf("the answer of %s %s is larger than %d MiB, the most the Go SDK reads: ask for less in one call", method, url, maxResponseBytes>>20)}
	}
	if status < 200 || status >= 400 {
		msg := fmt.Sprintf("HTTP %d from %s", status, url)
		var top map[string]json.RawMessage
		if json.Unmarshal(data, &top) == nil {
			var m string
			if json.Unmarshal(top["message"], &m) == nil && strings.TrimSpace(m) != "" {
				msg += ": " + strings.TrimSpace(m)
			}
		}
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: msg, StatusCode: status, ResponseBody: string(data), stage: ErrRequestFailed}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), StatusCode: status, ResponseBody: string(data), Err: err, stage: ErrInvalidResponse}
	}
	if raw, ok := top["error"]; ok && !pyjson.IsNull(raw) {
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: errorText(raw), StatusCode: status, ResponseBody: string(data), stage: ErrActionFailed}
	}
	if raw, ok := top["data"]; ok {
		return map[string]json.RawMessage{"payload": raw}, nil
	}
	return top, nil
}

// send makes the request and reads the whole answer, up to one byte past the most the SDK takes.
func send(req *http.Request) (status int, data []byte, err error) {
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	return resp.StatusCode, data, err
}

// errorText is the Python client's reading of a non-null "error": an object's "message" (as
// str() of whatever it holds), else str() of the value itself.
func errorText(raw json.RawMessage) string {
	if m, ok := pyjson.Object(raw)["message"]; ok {
		return pyjson.Str(m)
	}
	return pyjson.Str(raw)
}
