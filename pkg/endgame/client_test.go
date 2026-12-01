package endgame

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type captureRoundTripper struct {
	requests []*http.Request
}

func (c *captureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.requests = append(c.requests, req.Clone(req.Context()))
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)),
		Request:    req,
	}, nil
}

func TestClientSendsConfiguredHeadersOnEveryCall(t *testing.T) {
	transport := &captureRoundTripper{}
	client, err := NewClient(&http.Client{Transport: transport}, WithHeaders(map[string]string{
		"X-Test-Header": "abc",
	}))
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	if err := client.Initialize(); err != nil {
		t.Fatalf("Initialize returned error: %v", err)
	}
	if _, err := client.ListTools(); err != nil {
		t.Fatalf("ListTools returned error: %v", err)
	}

	if len(transport.requests) != 2 {
		t.Fatalf("captured %d requests, want 2", len(transport.requests))
	}
	for i, req := range transport.requests {
		if got := req.Header.Get("X-Test-Header"); got != "abc" {
			t.Fatalf("request %d X-Test-Header = %q, want abc", i, got)
		}
	}
}

func TestClientManagedProtocolHeadersWin(t *testing.T) {
	transport := &captureRoundTripper{}
	client, err := NewClient(&http.Client{Transport: transport}, WithHeaders(map[string]string{
		"Content-Type": "text/plain",
		"Accept":       "text/plain",
	}))
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	if err := client.Initialize(); err != nil {
		t.Fatalf("Initialize returned error: %v", err)
	}

	req := transport.requests[0]
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if got := req.Header.Get("Accept"); got != "application/json, text/event-stream" {
		t.Fatalf("Accept = %q, want application/json, text/event-stream", got)
	}
}

type staticResponseRoundTripper struct {
	contentType string
	body        string
}

func (s staticResponseRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{s.contentType}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Request:    req,
	}, nil
}

const toolErrorResult = `{"content":[{"type":"text","text":"account_ids must be a non-empty array"}],"isError":true}`

func TestCallToolReturnsErrorWhenResultIsError(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{
			name:        "json",
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":1,"result":` + toolErrorResult + `}`,
		},
		{
			name:        "sse",
			contentType: "text/event-stream",
			body:        "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":" + toolErrorResult + "}\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(&http.Client{Transport: staticResponseRoundTripper{contentType: tc.contentType, body: tc.body}})
			if err != nil {
				t.Fatalf("NewClient returned error: %v", err)
			}

			result, err := client.CallTool("search_meetings", map[string]any{})
			if err == nil {
				t.Fatalf("CallTool returned %#v and no error, want a tool error", result)
			}
			if !strings.Contains(err.Error(), "account_ids must be a non-empty array") {
				t.Fatalf("CallTool error = %q, want it to carry the tool's text", err)
			}
			if !strings.Contains(err.Error(), "search_meetings") {
				t.Fatalf("CallTool error = %q, want it to name the tool", err)
			}
		})
	}
}

func TestCallToolSucceedsWhenIsErrorFalse(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}],"isError":false}}`
	client, err := NewClient(&http.Client{Transport: staticResponseRoundTripper{contentType: "application/json", body: body}})
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	result, err := client.CallTool("web_search", map[string]any{})
	if err != nil {
		t.Fatalf("CallTool returned error: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "ok" {
		t.Fatalf("CallTool content = %#v, want one ok item", result.Content)
	}
}

func TestFollowupReturnsToolError(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"operation not found"}],"isError":true}}`
	client, err := NewClient(&http.Client{Transport: staticResponseRoundTripper{contentType: "application/json", body: body}})
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	status, answer, err := client.Followup("op-123")
	if err == nil {
		t.Fatalf("Followup returned status %q answer %q and no error, want a tool error", status, answer)
	}
	if !strings.Contains(err.Error(), "operation not found") {
		t.Fatalf("Followup error = %q, want it to carry the tool's text", err)
	}
}
