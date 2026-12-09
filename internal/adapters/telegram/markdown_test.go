package telegram

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type markdownRequest struct {
	method    string
	payload   sendMessagePayload
	messageID int
}

func markdownTestBot(t *testing.T, rejectHTML bool) (*Bot, *[]markdownRequest) {
	t.Helper()
	var requests []markdownRequest
	client := &http.Client{Transport: startupTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct {
			sendMessagePayload
			MessageID int `json:"message_id"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		requests = append(requests, markdownRequest{req.URL.Path, payload.sendMessagePayload, payload.MessageID})
		if rejectHTML && payload.ParseMode == "HTML" {
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"ok":false,"description":"Bad Request: can't parse entities"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":123}}`))}, nil
	})}
	return &Bot{apiBaseURL: "https://example.com", httpClient: client}, &requests
}

func TestTelegramRepliesRenderMarkdownLinks(t *testing.T) {
	bot, requests := markdownTestBot(t, false)
	conversation := &conversation{bot: bot, telegramTarget: telegramTarget{chatID: -123, threadID: 77}}
	const markdown = "[Docs **& API** for `a_b`](https://example.com/a_(b)?q=a_b&next=2 \"Documentation\")"
	const want = `<a href="https://example.com/a_(b)?q=a_b&amp;next=2">Docs <b>&amp; API</b> for a_b</a>`

	conversation.Answer(t.Context(), markdown)
	require.Len(t, *requests, 1)
	require.Equal(t, "/sendMessage", (*requests)[0].method)
	sent := (*requests)[0].payload
	require.Equal(t, 77, sent.MessageThreadID)
	require.Equal(t, "HTML", sent.ParseMode)
	require.Equal(t, want, sent.Text)

	conversation.statusID = 123
	conversation.Answer(t.Context(), markdown)
	require.Len(t, *requests, 3)
	require.Equal(t, "/sendMessage", (*requests)[1].method)
	sent = (*requests)[1].payload
	require.Equal(t, int64(-123), sent.ChatID)
	require.Equal(t, 77, sent.MessageThreadID)
	require.Equal(t, "HTML", sent.ParseMode)
	require.Equal(t, want, sent.Text)
	require.Equal(t, "/deleteMessage", (*requests)[2].method)
	require.Equal(t, 123, (*requests)[2].messageID)
}

func TestTelegramMarkdownRendersTablesAndPreservesEscaping(t *testing.T) {
	markdown := strings.Join([]string{
		`<blockquote expandable><b>Source</b>`,
		`<pre><code>&lt;svg&gt;*literal*&lt;/svg&gt;</code></pre></blockquote>`,
		"",
		`Name | Detail`,
		`:--- | ---:`,
		"`a_b` | [Docs](https://example.com) & x\\|y",
		`| <script> | [Unsafe](javascript:alert(1)) |`,
		"",
		"```txt",
		"*literal* <tag>",
		"```",
	}, "\n")

	messages := formatTelegramMessages(markdown)
	require.Len(t, messages, 1)
	got := messages[0].html
	require.Contains(t, got, "<blockquote expandable><b>Source</b>\n<pre><code>&lt;svg&gt;*literal*&lt;/svg&gt;</code></pre></blockquote>")
	require.Contains(t, got, `<b>Name</b>: <code>a_b</code>`)
	require.Contains(t, got, `<b>Detail</b>: <a href="https://example.com">Docs</a> &amp; x|y`)
	require.Contains(t, got, `<b>Name</b>: &lt;script&gt;`)
	require.Contains(t, got, `<b>Detail</b>: Unsafe`)
	require.NotContains(t, got, "javascript:")
	require.NotContains(t, got, "<script>")
	require.NotContains(t, got, "<table>")
	require.Contains(t, got, "<pre><code>*literal* &lt;tag&gt;\n</code></pre>")
}

func TestTelegramLongTableKeepsRenderedRowsInNewMessages(t *testing.T) {
	bot, requests := markdownTestBot(t, false)
	conversation := &conversation{bot: bot, telegramTarget: telegramTarget{chatID: -123, threadID: 77}, statusID: 123}
	row := "| Start | " + strings.Repeat("界", 700) + " |\n"
	markdown := "| Name | Details |\n| --- | --- |\n" + strings.Repeat(row, 7) + "| Finish | [Docs](https://example.com) |"

	conversation.Answer(t.Context(), markdown)
	require.Greater(t, len(*requests), 1)
	require.Equal(t, "/deleteMessage", (*requests)[len(*requests)-1].method)
	var output strings.Builder
	for _, request := range (*requests)[:len(*requests)-1] {
		reply := request.payload
		require.Equal(t, "HTML", reply.ParseMode)
		require.Equal(t, "/sendMessage", request.method)
		require.Equal(t, 77, reply.MessageThreadID)
		require.LessOrEqual(t, len(reply.Text), maxTelegramChunk)
		output.WriteString(reply.Text)
	}
	got := output.String()
	require.Equal(t, 7, strings.Count(got, "<b>Name</b>: Start"))
	require.Equal(t, 7*700, strings.Count(got, "界"))
	require.Contains(t, got, "<b>Name</b>: Finish")
	require.Contains(t, got, `<b>Details</b>: <a href="https://example.com">Docs</a>`)
	require.NotContains(t, got, "| --- |")
}

func TestTelegramRepliesRetryPlainTextIfHTMLIsRejected(t *testing.T) {
	const markdown = `[Docs](https://example.com)`
	for _, statusID := range []int{0, 123} {
		bot, requests := markdownTestBot(t, true)
		conversation := &conversation{bot: bot, telegramTarget: telegramTarget{chatID: -123, threadID: 77}, statusID: statusID}
		conversation.Answer(t.Context(), markdown)

		wantRequests := 2
		if statusID != 0 {
			wantRequests++
		}
		require.Len(t, *requests, wantRequests)
		first, retry := (*requests)[0], (*requests)[1]
		require.Equal(t, "/sendMessage", first.method)
		require.Equal(t, "/sendMessage", retry.method)
		require.Equal(t, "HTML", first.payload.ParseMode)
		require.Empty(t, retry.payload.ParseMode)
		require.Equal(t, markdown, retry.payload.Text)
	}
}

func TestTelegramFailedFinalSendKeepsProgressMessage(t *testing.T) {
	var requests []string
	bot := &Bot{apiBaseURL: "https://example.com", httpClient: &http.Client{Transport: startupTransport(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.Path)
		return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{"ok":false,"description":"Forbidden"}`))}, nil
	})}}
	view := &conversation{bot: bot, telegramTarget: telegramTarget{chatID: -123, threadID: 77}, statusID: 123}
	view.Answer(t.Context(), "The answer is ready.")
	view.Close(false)

	require.Equal(t, []string{"/sendMessage"}, requests)
	require.Equal(t, 123, view.statusID)
}
