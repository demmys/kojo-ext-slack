package slackbot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/loppo-llc/kojo-ext-slack/internal/agent"
	"github.com/loppo-llc/kojo-ext-slack/internal/chathistory"
	"github.com/slack-go/slack"
)

// spawnSlack is a Slack API that records posts and answers permalinks.
type spawnSlack struct {
	mu    sync.Mutex
	posts []map[string]string
}

func (s *spawnSlack) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/chat.postMessage":
			s.mu.Lock()
			s.posts = append(s.posts, map[string]string{"channel": r.FormValue("channel"), "text": r.FormValue("text"), "thread_ts": r.FormValue("thread_ts")})
			n := len(s.posts)
			s.mu.Unlock()
			if n == 1 {
				fmt.Fprint(w, `{"ok":true,"channel":"C1","ts":"999.000"}`)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"channel":"C1","ts":"999.%03d"}`, n)
		case "/chat.getPermalink":
			fmt.Fprintf(w, `{"ok":true,"channel":"C1","permalink":"https://slack.example/p%s"}`, r.FormValue("message_ts"))
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *spawnSlack) post(i int) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.posts) {
		return nil
	}
	return s.posts[i]
}

func TestBotSpawnThread(t *testing.T) {
	sl := &spawnSlack{}
	srv := sl.serve(t)
	mgr := &steerTestMgr{turns: make(chan string, 4)}
	bot := newTestBot(t, agent.SlackBotConfig{})
	defer bot.cancel()
	bot.api = slack.New("xoxb-test", slack.OptionAPIURL(srv.URL+"/"))
	bot.mgr = mgr
	if err := chathistory.WriteMessages(chathistory.HistoryFilePath(bot.agentDataDir, platformSlack, "C1", "100.200"),
		[]chathistory.HistoryMessage{{Platform: platformSlack, ChannelID: "C1", ThreadID: "100.200", MessageID: "100.200", Text: "hi"}}); err != nil {
		t.Fatal(err)
	}

	key, link, err := bot.SpawnThread(context.Background(), slackSessionKey("test-agent", "C1", "100.200"), "PR <!channel> & go", "BRIEF")
	if err != nil {
		t.Fatal(err)
	}
	if key != slackSessionKey("test-agent", "C1", "999.000") || link != "https://slack.example/p999.000" {
		t.Fatalf("key, link = %q, %q", key, link)
	}
	parent := sl.post(0)
	if parent["channel"] != "C1" || parent["thread_ts"] != "" {
		t.Fatalf("parent post = %v, want a top-level post in C1", parent)
	}
	want := "🧵 *PR &lt;!channel&gt; &amp; go*\n<https://slack.example/p100.200|元のスレッド> から分岐したスレッドです"
	if parent["text"] != want {
		t.Fatalf("parent text = %q, want %q", parent["text"], want)
	}

	var prompt string
	select {
	case prompt = <-mgr.turns:
	case <-time.After(5 * time.Second):
		t.Fatal("the spawned turn did not start")
	}
	for _, s := range []string{"[system message]", "BRIEF", "## The original conversation", "thread_ts 100.200", "https://slack.example/p100.200",
		chathistory.HistoryFilePath(bot.agentDataDir, platformSlack, "C1", "100.200")} {
		if !strings.Contains(prompt, s) {
			t.Errorf("turn prompt missing %q:\n%s", s, prompt)
		}
	}

	msgs, err := chathistory.LoadHistory(chathistory.HistoryFilePath(bot.agentDataDir, platformSlack, "C1", "999.000"))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) == 0 || msgs[0].Text != want || !msgs[0].IsBot {
		t.Fatalf("new thread history = %+v", msgs)
	}
	// The turn slot is given back once the turn ends.
	deadline := time.Now().Add(5 * time.Second)
	for len(bot.sem) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("turn slot not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBotSpawnThreadRejectsForeignKeyAndFullBot(t *testing.T) {
	bot := newTestBot(t, agent.SlackBotConfig{})
	defer bot.cancel()
	for _, key := range []string{"other:slack:C1:1.1", "test-agent:discord:C1:1.1", "test-agent:slack:C1"} {
		if _, _, err := bot.SpawnThread(context.Background(), key, "t", "p"); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}
	for i := 0; i < cap(bot.sem); i++ {
		bot.sem <- struct{}{}
	}
	if _, _, err := bot.SpawnThread(context.Background(), slackSessionKey("test-agent", "C1", "1.1"), "t", "p"); err == nil {
		t.Fatal("spawn accepted with no free turn slot")
	}
	if len(bot.sem) != cap(bot.sem) {
		t.Fatal("refused spawn changed the turn slots")
	}
}
