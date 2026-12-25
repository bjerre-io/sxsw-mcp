package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A request under way when the server is told to stop is still answered.
func TestServeFinishes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	begun := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(begun)
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "saved")
	})}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, srv, ln, 5*time.Second) }()
	answer := make(chan string, 1)
	go func() {
		res, err := http.Get("http://" + ln.Addr().String())
		if err != nil {
			answer <- err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		answer <- string(b)
	}()
	<-begun
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-answer:
		if got != "saved" {
			t.Fatalf("answer: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("the server ended before it had answered")
	}
}

// A client that listens for changed tools keeps its request open until it leaves; a server
// told to stop ends it with an answer and doesn't wait for the client.
func TestServeEndsListens(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	srv, _, _ := setupCtx(t, ctx)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, &http.Server{Handler: srv.Config.Handler}, ln, 3*time.Second) }()

	req, err := http.NewRequest("POST", "http://"+ln.Addr().String()+"/mcp/sxsw", strings.NewReader(`{"jsonrpc": "2.0", "id": 7,
		"method": "subscriptions/listen", "params": {"notifications": {"toolsListChanged": true}, "_meta": {
		"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": {},
		"io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"Authorization": "Bearer " + token(t, nil, key), "Content-Type": "application/json",
		"Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "subscriptions/listen",
	} {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	stream := bufio.NewReader(res.Body)
	for got := ""; !strings.Contains(got, "subscriptions/acknowledged"); {
		line, err := stream.ReadString('\n')
		if got += line; err != nil {
			t.Fatalf("status %d, no acknowledgement: %v\n%s", res.StatusCode, err, got)
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(stream); err != nil || !strings.Contains(string(rest), `"result"`) {
		t.Fatalf("the stream ended with %q, %v", rest, err)
	}
}
