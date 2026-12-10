package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientComplete(t *testing.T) {
	var got ClaudeRequest
	var key, ver string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ver = r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		w.Write([]byte(`{"content":[{"type":"text","text":"hello"}]}`))
	}))
	defer srv.Close()
	out, err := NewClient("k", "claude-sonnet-5-5").WithBaseURL(srv.URL).Complete("be brief", "hi", 123)
	if err != nil || out != "hello" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if key != "k" || ver == "" || got.System != "be brief" || got.MaxTokens != 123 || got.Model != "claude-sonnet-5-5" || got.Messages[0].Content != "hi" {
		t.Errorf("request = %+v key=%q ver=%q", got, key, ver)
	}
}

func TestClientCompleteErrors(t *testing.T) {
	status := 500
	body := `boom`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); w.Write([]byte(body)) }))
	defer srv.Close()
	c := NewClient("k", "m").WithBaseURL(srv.URL)
	if _, err := c.Complete("", "x", 10); err == nil {
		t.Error("expected error on 500")
	}
	status, body = 200, `{"content":[]}`
	if _, err := c.Complete("", "x", 10); err == nil {
		t.Error("expected error on empty content")
	}
}

func TestSystemOmittedWhenEmpty(t *testing.T) {
	b, _ := json.Marshal(ClaudeRequest{Model: "m", MaxTokens: 1})
	if string(b) == "" || json.Valid(b) == false {
		t.Fatal("bad json")
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	if _, ok := m["system"]; ok {
		t.Error("empty system prompt must be omitted so existing callers are unchanged")
	}
}
