package socketio

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type tokenLog struct{ renewed chan bool }

func (l tokenLog) Token(_ context.Context, renew bool) (string, error) {
	l.renewed <- renew
	return "secret", nil
}

func serve(t *testing.T, talk func(send func(string), next func() string, visit int)) (*Client, tokenLog) {
	t.Helper()
	visits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/socket.io/" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("wrong request: %s %v", r.URL, r.Header)
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		send := func(text string) { _ = conn.Write(r.Context(), websocket.MessageText, []byte(text)) }
		next := func() string {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			_, data, _ := conn.Read(ctx)
			return string(data)
		}
		visits++
		send(`0{"sid":"a","pingInterval":25000,"pingTimeout":20000}`)
		if got := next(); got != "40" {
			t.Errorf("wanted to connect, got %q", got)
		}
		talk(send, next, visits)
	}))
	t.Cleanup(server.Close)
	tokens := tokenLog{make(chan bool, 10)}
	client, err := New(server.URL, tokens)
	if err != nil {
		t.Fatal(err)
	}
	return client, tokens
}

func run(t *testing.T, client *Client) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	go func() { _ = client.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return ctx
}

func TestTalksToMaple(t *testing.T) {
	finished := make(chan struct{})
	client, _ := serve(t, func(send func(string), next func() string, _ int) {
		send(`40{"sid":"b"}`)
		if got := next(); got != `420["peer:register",{"name":"Echo"}]` {
			t.Errorf("asked %q", got)
		}
		send("2")
		if got := next(); got != "3" {
			t.Errorf("answered a ping with %q", got)
		}
		send(`421["unknown",{}]`)
		send(`4217["connect:command",{"command":{"type":"next"}}]`)
		if got := next(); got != `4317[{"did":"next"}]` {
			t.Errorf("answered %q", got)
		}
		send(`430[{"ok":true}]`)
		if got := next(); got != `42["connect:state",null]` {
			t.Errorf("sent %q", got)
		}
		close(finished)
		next()
	})
	client.On("connect:command", func(args []json.RawMessage, reply Reply) {
		var request struct{ Command struct{ Type string } }
		_ = json.Unmarshal(args[0], &request)
		reply(map[string]string{"did": request.Command.Type})
	})
	client.OnConnect(func(ctx context.Context) {
		var answer struct{ OK bool }
		if err := client.Ask(ctx, "peer:register", map[string]string{"name": "Echo"}, &answer); err != nil || !answer.OK {
			t.Errorf("answer was %+v, %v", answer, err)
		}
		if err := client.Emit(ctx, "connect:state", nil); err != nil {
			t.Error(err)
		}
	})
	ctx := run(t, client)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("it never finished")
	}
}

func TestReconnectsWithANewToken(t *testing.T) {
	client, tokens := serve(t, func(send func(string), next func() string, visit int) {
		if visit == 1 {
			send(`44{"message":"Authentication error: Invalid session"}`)
			return
		}
		send(`40{"sid":"b"}`)
		next()
	})
	connected := make(chan struct{})
	client.OnConnect(func(context.Context) { close(connected) })
	ctx := run(t, client)
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("it never reconnected")
	}
	if first, second := <-tokens.renewed, <-tokens.renewed; first || !second {
		t.Errorf("renewed %v then %v", first, second)
	}
}

func TestAskFailsWhenTheConnectionDrops(t *testing.T) {
	client, _ := serve(t, func(send func(string), next func() string, _ int) {
		send(`40{"sid":"b"}`)
		next()
	})
	if err := client.Emit(context.Background(), "x", nil); !errors.Is(err, ErrDisconnected) {
		t.Errorf("sent while offline: %v", err)
	}
	result := make(chan error, 1)
	client.OnConnect(func(ctx context.Context) {
		var answer any
		err := client.Ask(ctx, "x", nil, &answer)
		select {
		case result <- err:
		default:
		}
	})
	ctx := run(t, client)
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "not connected") {
			t.Errorf("got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("it kept waiting")
	}
}
