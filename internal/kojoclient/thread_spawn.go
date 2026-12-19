package kojoclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// threadSpawner is the optional handler capability behind thread_spawn. The
// Slack bot implements it. Keys are full session keys.
type threadSpawner interface {
	SpawnThread(ctx context.Context, sourceKey, title, prompt string) (sessionKey, url string, err error)
}

// threadSpawnResult is what a thread_spawn is acknowledged with. The
// session key is package-relative, like every key on the wire.
type threadSpawnResult struct {
	SessionKey string `json:"sessionKey"`
	URL        string `json:"url,omitempty"`
}

// spawnThread serves kojo's request to open a new Slack thread branched
// from evt.SessionKey and start a turn in it with evt.Prompt.
func (c *Client) spawnThread(s *eventSession, evt pushEvent) (json.RawMessage, error) {
	if evt.SessionKey == "" || evt.Title == "" || evt.Prompt == "" {
		return nil, errors.New("thread_spawn is missing its session key, title or prompt")
	}
	spawner, ok := s.h.(threadSpawner)
	if !ok {
		return nil, errors.New("the Slack handler cannot spawn threads")
	}
	key, url, err := spawner.SpawnThread(s.ctx, c.fullKey(evt.SessionKey), evt.Title, evt.Prompt)
	if err != nil {
		return nil, err
	}
	suffix, ok := strings.CutPrefix(key, c.keyPrefix())
	if !ok || suffix == "" {
		return nil, fmt.Errorf("spawned thread has a session key outside this package: %q", key)
	}
	return json.Marshal(threadSpawnResult{SessionKey: suffix, URL: url})
}
