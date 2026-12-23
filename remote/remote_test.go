package remote_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Zenavo-App/zenavo-mcp/remote"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// connect opens an MCP client on a hosted server whose tools call a fake API that answers with status and body.
func connect(t *testing.T, status int, body string) (*mcp.ClientSession, *[]string) {
	t.Helper()
	var calls []string
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(rest.Close)
	srv := httptest.NewServer(remote.Handler(func(r *http.Request) remote.Session {
		return remote.Session{API: rest.URL, HTTP: rest.Client(), Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Scope: "deploy"}
	}))
	t.Cleanup(srv.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{"zv_pat_one"}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, &calls
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestToolsUseTheRequestsToken(t *testing.T) {
	cs, calls := connect(t, 200, `{"user":{"email":"dev@example.com"},"teams":[]}`)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(list.Tools) < 12 {
		t.Fatalf("tools %v %v", list, err)
	}
	if text, isErr := call(t, cs, "whoami", nil); isErr || !strings.Contains(text, "dev@example.com") {
		t.Fatalf("whoami %q", text)
	}
	if len(*calls) != 1 || (*calls)[0] != "GET /api/auth/me Bearer zv_pat_one" {
		t.Fatalf("calls %v", *calls)
	}
}

// Nobody has a terminal here: errors point to the app's connector settings.
func TestErrorsNeverSendPeopleToATerminal(t *testing.T) {
	for _, status := range []int{401, 403} {
		cs, _ := connect(t, status, `{"detail":"No"}`)
		if text, isErr := call(t, cs, "whoami", nil); !isErr || strings.Contains(text, "zenavo-mcp login") || !strings.Contains(text, "connect") {
			t.Fatalf("%d: %q", status, text)
		}
	}
}
