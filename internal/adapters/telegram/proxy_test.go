package telegram

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTelegramProxyTunnelsBotRequests(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot101:fixture/getUpdates" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":[{"update_id":42}]}`)
	}))
	defer api.Close()
	target, _ := url.Parse(api.URL)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "unreachable.invalid:443" || r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
			http.Error(w, "bad tunnel", 403)
			return
		}
		upstream, err := net.Dial("tcp", target.Host)
		if err != nil {
			http.Error(w, "upstream", 502)
			return
		}
		defer upstream.Close()
		downstream, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer downstream.Close()
		fmt.Fprint(buf, "HTTP/1.1 200 Connection Established\r\n\r\n")
		if err := buf.Flush(); err != nil {
			return
		}
		go io.Copy(upstream, downstream)
		io.Copy(downstream, upstream)
	}))
	defer proxy.Close()
	endpoint, _ := url.Parse(proxy.URL)
	endpoint.User = url.UserPassword("u", "p")
	bot, err := NewBot("101:fixture", endpoint.String(), nil, nil)
	require.NoError(t, err)
	defer bot.Stop()
	tr := bot.httpClient.Transport.(*http.Transport)
	defer tr.CloseIdleConnections()
	tr.TLSClientConfig = api.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = target.Hostname()
	bot.apiBaseURL = "https://unreachable.invalid/bot101:fixture"
	updates, err := bot.getUpdates(t.Context(), 0, 1)
	require.NoError(t, err)
	require.Len(t, updates, 1)
	require.EqualValues(t, 42, updates[0].UpdateID)
}

func TestTelegramProxyConfiguration(t *testing.T) {
	for _, raw := range []string{"socks5://127.0.0.1:1080", "socks5h://user:pass@[::1]:1080", "https://proxy.example"} {
		bot, err := NewBot("101:fixture", raw, nil, nil)
		require.NoError(t, err)
		u, err := bot.httpClient.Transport.(*http.Transport).Proxy(&http.Request{})
		require.NoError(t, err)
		require.Equal(t, raw, u.String())
		bot.Stop()
	}
	for _, raw := range []string{"mtproto://localhost", "http://secret%zz@host", "socks5://", "http://host:99999", "http://host/path"} {
		_, err := NewBot("101:fixture", raw, nil, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret")
	}
}

func TestTelegramSOCKSResolvesDestinationAtProxy(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	done := make(chan error, 1)
	go func() { done <- serveTestSOCKS(listener) }()
	bot, err := NewBot("101:fixture", "socks5h://"+listener.Addr().String(), nil, nil)
	require.NoError(t, err)
	defer bot.Stop()
	bot.apiBaseURL = "http://upstream.invalid/bot101:fixture"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	updates, err := bot.getUpdates(ctx, 0, 1)
	require.NoError(t, err)
	require.Empty(t, updates)
	require.NoError(t, <-done)
}

func serveTestSOCKS(listener net.Listener) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	expect := func(want []byte) error {
		got := make([]byte, len(want))
		if _, err := io.ReadFull(conn, got); err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("unexpected SOCKS handshake %x", got)
		}
		return nil
	}
	if err := expect([]byte{5, 1, 0}); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return err
	}
	const host = "upstream.invalid"
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	if err := expect(append(request, 0, 80)); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}); err != nil {
		return err
	}
	r, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.URL.Path != "/bot101:fixture/getUpdates" {
		return fmt.Errorf("unexpected request path")
	}
	_, err = fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n", `{"ok":true,"result":[]}`)
	return err
}
