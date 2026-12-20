package kojoclient

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type spawnCall struct{ sourceKey, title, prompt string }

// spawningHandler is a handler that can also spawn threads, like the bot.
type spawningHandler struct {
	*fakeHandler
	calls chan spawnCall
	key   string
	url   string
	err   error
}

func (h *spawningHandler) SpawnThread(_ context.Context, sourceKey, title, prompt string) (string, string, error) {
	h.calls <- spawnCall{sourceKey, title, prompt}
	return h.key, h.url, h.err
}

func TestEventsThreadSpawn(t *testing.T) {
	srv := newEventsServer(t)
	c, _ := newTestClient(t, srv)
	h := &spawningHandler{fakeHandler: newFakeHandler(), calls: make(chan spawnCall, 4),
		key: testAgent + ":slack:C1:999.000", url: "https://slack.example/p999"}
	conn := connect(t, c, srv, h)

	conn.send(map[string]any{"type": "thread_spawn", "requestId": "r1", "sessionKey": testWire, "title": "Do it", "prompt": "brief"})
	if got, want := waitFor(t, h.calls, "the spawn"), (spawnCall{testKey, "Do it", "brief"}); got != want {
		t.Fatalf("spawn = %+v, want %+v", got, want)
	}
	ack := waitFor(t, srv.acks, "handoff-ack")
	want := map[string]any{"requestId": "r1", "result": map[string]any{"sessionKey": "C1:999.000", "url": "https://slack.example/p999"}}
	if !reflect.DeepEqual(ack, want) {
		t.Fatalf("ack = %v, want %v", ack, want)
	}

	// A failure travels back as the error, without a result.
	h.err = errors.New("channel_not_found")
	conn.send(map[string]any{"type": "thread_spawn", "requestId": "r2", "sessionKey": testWire, "title": "Do it", "prompt": "brief"})
	waitFor(t, h.calls, "the second spawn")
	if ack := waitFor(t, srv.acks, "handoff-ack"); !reflect.DeepEqual(ack, map[string]any{"requestId": "r2", "error": "channel_not_found"}) {
		t.Fatalf("ack = %v", ack)
	}

	// A key outside this package is not passed on as a success.
	h.err, h.key = nil, "other:slack:C1:1.1"
	conn.send(map[string]any{"type": "thread_spawn", "requestId": "r3", "sessionKey": testWire, "title": "Do it", "prompt": "brief"})
	waitFor(t, h.calls, "the third spawn")
	if ack := waitFor(t, srv.acks, "handoff-ack"); ack["error"] == nil || ack["result"] != nil {
		t.Fatalf("ack = %v", ack)
	}
}

func TestEventsThreadSpawnWithoutSpawnerIsRefused(t *testing.T) {
	srv := newEventsServer(t)
	c, _ := newTestClient(t, srv)
	conn := connect(t, c, srv, newFakeHandler())

	conn.send(map[string]any{"type": "thread_spawn", "requestId": "r1", "sessionKey": testWire, "title": "t", "prompt": "p"})
	if ack := waitFor(t, srv.acks, "handoff-ack"); ack["requestId"] != "r1" || ack["error"] == nil {
		t.Fatalf("ack = %v", ack)
	}
	conn.send(map[string]any{"type": "thread_spawn", "requestId": "r2", "title": "t", "prompt": "p"})
	if ack := waitFor(t, srv.acks, "handoff-ack"); ack["requestId"] != "r2" || ack["error"] == nil {
		t.Fatalf("ack without session key = %v", ack)
	}
}
