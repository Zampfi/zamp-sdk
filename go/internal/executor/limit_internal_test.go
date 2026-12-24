package executor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An answer over the cap is refused in words: cut short, it would read as broken JSON.
func TestAnAnswerOverTheCapIsRefused(t *testing.T) {
	defer func(n int64) { maxResponseBytes = n }(maxResponseBytes)
	maxResponseBytes = 64
	big := `{"id":"a1","status":"COMPLETED","result":"` + strings.Repeat("x", 100) + `","error":null}`
	fits := `{"id":"a1","status":"COMPLETED","result":"` + strings.Repeat("x", 64-len(`{"id":"a1","status":"COMPLETED","result":"","error":null}`)) + `","error":null}`
	for body, ok := range map[string]bool{big: false, fits: true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		_, err := Execute(context.Background(), Request{Action: "x", Mode: ExecutionModeInline, Config: SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}})
		srv.Close()
		var pe *HttpClientError
		if ok && err != nil || !ok && (!errors.As(err, &pe) || !errors.Is(err, ErrInvalidResponse) || !strings.Contains(err.Error(), "larger than")) {
			t.Fatalf("%d bytes: got %v", len(body), err)
		}
	}
}
