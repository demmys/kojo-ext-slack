package slackbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/loppo-llc/kojo-ext-slack/internal/chathistory"
	"github.com/slack-go/slack"
)

// threadSpawnSlackTimeout bounds the Slack calls that open a spawned
// thread; kojo gives up on the whole request after 30 seconds. Each
// permalink lookup, which is optional, gets at most threadSpawnPermalinkTimeout
// of it so a slow one cannot starve the post.
const (
	threadSpawnSlackTimeout     = 20 * time.Second
	threadSpawnPermalinkTimeout = 5 * time.Second
)

// SpawnThread opens a new thread in the channel of the conversation named by
// sourceKey, marks it as branched from that conversation, and starts a turn
// there with prompt. kojo asks for it when the agent, at a person's request,
// moves a piece of work out of the conversation. It returns the new
// thread's session key and, when Slack gives one, its permalink.
//
// The turn belongs to whoever owns the source conversation's running turn
// (the person who asked), so they can answer its questions and !stop it;
// without one anyone in the thread may stop it, like a background turn.
func (b *Bot) SpawnThread(ctx context.Context, sourceKey, title, prompt string) (string, string, error) {
	channel, sourceTS, ok := b.parseSlackSessionKey(b.agentID, sourceKey)
	if !ok {
		return "", "", fmt.Errorf("not a Slack thread of this agent: %q", sourceKey)
	}
	if b.ctx.Err() != nil {
		return "", "", errors.New("the Slack bot is stopping")
	}
	// Take a turn slot first: once the thread is posted its turn must run.
	select {
	case b.sem <- struct{}{}:
	default:
		return "", "", errors.New("the Slack bot is handling too many conversations; try again shortly")
	}
	started := false
	defer func() {
		if !started {
			<-b.sem
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, threadSpawnSlackTimeout)
	defer cancel()
	sourceLink := b.permalink(ctx, channel, sourceTS)
	origin := "元のスレッド"
	if sourceLink != "" {
		origin = "<" + sourceLink + "|元のスレッド>"
	}
	parentText := "🧵 *" + escapeSlackText(title) + "*\n" + origin + " から分岐したスレッドです"
	prompt += b.spawnSourceReference(channel, sourceTS, sourceLink)
	owner := b.activeTurnOwner(channel, sourceTS)
	var threadTS string
	outcome, err := b.withRateLimitRetry(ctx, func() error {
		_, ts, err := b.api.PostMessageContext(ctx, channel, slack.MsgOptionText(parentText, false))
		threadTS = ts
		return err
	}, func(time.Duration) {})
	if outcome != rlSuccess || threadTS == "" {
		if err == nil {
			err = errors.New("Slack returned no message timestamp")
		}
		return "", "", fmt.Errorf("post the new thread: %w", err)
	}
	// From here on nothing waits on Slack until the turn is queued and
	// registered, so a reply someone posts in the new thread lands behind it.
	reservation, arrival := b.reserveThreadPair(channel, threadTS)

	// The parent is the new thread's first history entry: the turn sees it
	// as its transcript, and a reply in the thread after the agent's first
	// answer reaches the bot without a mention (see shouldAutoReply).
	parent := chathistory.HistoryMessage{
		Platform: platformSlack, ChannelID: channel, ThreadID: threadTS, MessageID: threadTS,
		UserID: b.botUserID, UserName: "assistant", Text: parentText,
		Timestamp: time.Now().Format(time.RFC3339), IsBot: true,
	}
	if b.agentDataDir != "" {
		path := chathistory.HistoryFilePath(b.agentDataDir, platformSlack, channel, threadTS)
		if err := chathistory.WriteMessages(path, []chathistory.HistoryMessage{parent}); err != nil {
			b.logger.Warn("thread spawn: failed to save the new thread's first message", "channel", channel, "threadTS", threadTS, "err", err)
		}
	}

	turnCtx, turnCancel, userStop := newTurnContext(b.ctx)
	active := b.registerActiveTurnWith(channel, threadTS, nil, owner, owner == "", userStop)
	started = true
	go func() {
		defer func() { <-b.sem }()
		b.sendToAgentTurnReserved(b.ctx, channel, threadTS, threadTS, "", prompt, "", owner, "", nil, true, "",
			[]chathistory.HistoryMessage{parent}, reservation, arrival, turnCtx, turnCancel, active)
	}()
	b.logger.Info("thread spawned", "channel", channel, "source", sourceTS, "threadTS", threadTS)
	return slackSessionKey(b.agentID, channel, threadTS), b.permalink(ctx, channel, threadTS), nil
}

// spawnSourceReference tells the spawned turn how to reach the conversation
// it came from.
func (b *Bot) spawnSourceReference(channel, sourceTS, sourceLink string) string {
	var sb strings.Builder
	sb.WriteString("\n## The original conversation\n\n")
	fmt.Fprintf(&sb, "- Slack channel %s, thread_ts %s", channel, sourceTS)
	if sourceLink != "" {
		fmt.Fprintf(&sb, " (%s)", sourceLink)
	}
	sb.WriteString(". Slack tools that read a thread's replies show it as it is now.\n")
	if b.agentDataDir != "" {
		path := chathistory.HistoryFilePath(b.agentDataDir, platformSlack, channel, sourceTS)
		if chathistory.HasHistory(path) {
			fmt.Fprintf(&sb, "- kojo's local copy of its history (JSON lines, may lag behind Slack): `%s`\n", path)
		}
	}
	return sb.String()
}

// activeTurnOwner returns the person whose turn is running at the head of a
// thread, or "" when none is or it is an internal turn.
func (b *Bot) activeTurnOwner(channel, threadTS string) string {
	b.activeTurnsMu.Lock()
	defer b.activeTurnsMu.Unlock()
	turns := b.activeTurns[activeTurnKey(channel, threadTS)]
	if len(turns) == 0 {
		return ""
	}
	return turns[0].ownerUserID
}

// permalink returns a message's permalink, or "" when Slack does not give one.
func (b *Bot) permalink(ctx context.Context, channel, ts string) string {
	ctx, cancel := context.WithTimeout(ctx, threadSpawnPermalinkTimeout)
	defer cancel()
	link, err := b.api.GetPermalinkContext(ctx, &slack.PermalinkParameters{Channel: channel, Ts: ts})
	if err != nil {
		b.logger.Debug("thread spawn: no permalink", "channel", channel, "ts", ts, "err", err)
		return ""
	}
	return link
}

// escapeSlackText escapes the characters Slack's mrkdwn treats as control
// sequences, so a title cannot ping (<!channel>) or link.
func escapeSlackText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
