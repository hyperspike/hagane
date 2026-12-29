package hags

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	hagane "github.com/hyperspike/hagane/client"
)

// --- chat ------------------------------------------------------------------

// conversationName is how a conversation reads in a list.
func conversationName(cv hagane.Conversation) string {
	switch cv.Kind {
	case hagane.ConversationKindChannel:
		org := ""
		if cv.Org != nil {
			org = *cv.Org + " "
		}
		return org + "#" + cv.Name
	case hagane.ConversationKindDirect:
		if cv.People != nil {
			names := make([]string, 0, len(*cv.People))
			for _, p := range *cv.People {
				names = append(names, p.Login)
			}
			return strings.Join(names, ", ")
		}
	case hagane.ConversationKindThread, hagane.ConversationKindTask:
		if cv.Repository != nil && cv.IssueNumber != nil {
			return fmt.Sprintf("%s#%d", *cv.Repository, *cv.IssueNumber)
		}
	}
	return cv.Name
}

func (c *cmd) chatList(args []string) error {
	fs := c.flags("chat list", false, true)
	limit := fs.Int("limit", 30, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var page hagane.ConversationPage
	if err := c.do(http.MethodGet, "/user/conversations", url.Values{"limit": {strconv.Itoa(min(max(*limit, 1), 100))}}, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No conversations.")
		return nil
	}
	tw := c.table()
	for _, cv := range page.Items {
		when := ""
		if cv.LastMessageAt != nil {
			when = day(*cv.LastMessageAt)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d unread\t%s\t%s\n", conversationName(cv), cv.Kind, cv.Unread, when, cv.Id)
	}
	return tw.Flush()
}

// chatFlags are read's and send's: an issue's thread by number, or a
// channel (or any conversation, by id) with --channel.
type chatFlags struct {
	channel, org string
}

// messagesPath is the messages of what pos and f name: an issue's or pull
// request's thread, or a channel of the org (--org, else the
// repository's owner) by name, or any conversation by id.
func (c *cmd) messagesPath(pos []string, f chatFlags) (string, error) {
	if f.channel == "" {
		n, err := number(pos, "issue or pull request")
		if err != nil {
			return "", fmt.Errorf("%w, or --channel NAME", err)
		}
		rp, err := c.repoPath()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s/issues/%d/chat/messages", rp, n), nil
	}
	if len(pos) > 0 {
		return "", errors.New("give an issue number or --channel, not both")
	}
	if id, err := uuid.Parse(f.channel); err == nil {
		return "/conversations/" + id.String() + "/messages", nil
	}
	org := f.org
	if org == "" {
		if _, err := c.repoPath(); err != nil {
			return "", fmt.Errorf("whose channel? give --org ORG: %w", err)
		}
		org = c.owner
	}
	var chans hagane.ConversationPage
	if err := c.do(http.MethodGet, "/orgs/"+url.PathEscape(org)+"/channels", nil, nil, &chans); err != nil {
		return "", err
	}
	name := strings.TrimPrefix(f.channel, "#")
	for _, cv := range chans.Items {
		if cv.Name == name {
			return "/conversations/" + cv.Id.String() + "/messages", nil
		}
	}
	return "", fmt.Errorf("%s has no channel #%s you can read", org, name)
}

func (c *cmd) chatRead(args []string) error {
	fs := c.flags("chat read", true, true)
	var f chatFlags
	fs.StringVar(&f.channel, "channel", "", "a channel's name, or a conversation's id, instead of an issue's thread")
	fs.StringVar(&f.org, "org", "", "the channel's org (default: the repository's owner)")
	limit := fs.Int("limit", 30, "the newest this many (1-100)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	path, err := c.messagesPath(pos, f)
	if err != nil {
		return err
	}
	var page hagane.ChatMessagePage
	if err := c.do(http.MethodGet, path, url.Values{"limit": {strconv.Itoa(min(max(*limit, 1), 100))}}, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No messages.")
		return nil
	}
	for i, m := range page.Items {
		if i > 0 {
			fmt.Fprintln(c.Stdout)
		}
		who := "Hagane"
		if m.Author != nil {
			who = m.Author.Login
		}
		fmt.Fprintf(c.Stdout, "— %s, %s\n", who, m.CreatedAt.UTC().Format("2006-01-02 15:04"))
		if m.ReplyTo != nil {
			fmt.Fprintf(c.Stdout, "> %s\n", m.ReplyTo.Excerpt)
		}
		switch {
		case m.Deleted:
			fmt.Fprintln(c.Stdout, "(deleted)")
		default:
			fmt.Fprintln(c.Stdout, strings.TrimSpace(m.Body))
		}
	}
	return nil
}

func (c *cmd) chatSend(args []string) error {
	fs := c.flags("chat send", true, false)
	var f chatFlags
	fs.StringVar(&f.channel, "channel", "", "a channel's name, or a conversation's id, instead of an issue's thread")
	fs.StringVar(&f.org, "org", "", "the channel's org (default: the repository's owner)")
	body := fs.String("body", "", "the message (- for stdin)")
	bodyFile := fs.String("body-file", "", "read the message from a file (- for stdin)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	b, err := c.text(*body, *bodyFile)
	if err != nil {
		return err
	}
	if b == nil || strings.TrimSpace(*b) == "" {
		return errors.New("--body or --body-file is required")
	}
	path, err := c.messagesPath(pos, f)
	if err != nil {
		return err
	}
	var m hagane.ChatMessage
	if err := c.do(http.MethodPost, path, nil, hagane.CreateChatMessage{Body: *b}, &m); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Sent, message %d.\n", m.Pos)
	return nil
}
