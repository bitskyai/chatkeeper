//go:build !noslack

package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/chromedp/chromedp"
	"github.com/zalando/go-keyring"
)

// childMain runs the real app in a killable process. File-backed credentials
// are confined to the fresh home and survive SIGKILL; no OS keychain is touched.
func childMain() {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	// CK_HARNESS_APPLOG names a file for the app's own log, which says why
	// a thread was kept or a read refused; without it the log is dropped.
	if name := os.Getenv("CK_HARNESS_APPLOG"); name != "" {
		if f, e := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); e == nil {
			slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug})))
		}
	}
	keyring.MockInitWithError(errors.New("acceptance uses private file store"))
	var b [24]byte
	if _, e := rand.Read(b[:]); e != nil {
		os.Exit(2)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	if p := os.Getenv("CK_HARNESS_PROXY"); p != "" {
		u, e := url.Parse(p)
		if e != nil || u.Hostname() != "127.0.0.1" {
			os.Exit(2)
		}
		client.Transport = redirectTransport{u: u}
	}
	a, e := web.NewApp(web.Options{Home: os.Getenv("CHATKEEPER_HOME"), Mode: "desktop", Host: "127.0.0.1", LaunchToken: hex.EncodeToString(b[:]), HTTP: client})
	if e != nil {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": redact(e.Error())})
		os.Exit(2)
	}
	defer a.Close()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		os.Exit(2)
	}
	base := "http://" + listener.Addr().String()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"base": base, "launch": a.LaunchURL(base)})
	server := http.Server{Handler: a, ReadHeaderTimeout: 5 * time.Second}
	_ = server.Serve(listener)
}

type redirectTransport struct{ u *url.URL }

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	u := *r.URL
	u.Scheme = t.u.Scheme
	u.Host = t.u.Host
	c.URL = &u
	c.Header.Set("X-CK-Upstream-Host", r.URL.Host)
	return http.DefaultTransport.RoundTrip(c)
}
func (h *harness) start() error {
	if h.proxy == nil {
		h.proxy = httptest.NewServer(http.HandlerFunc(h.proxyHandler))
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	cmd := exec.CommandContext(h.ctx, exe)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "CK_") || strings.HasPrefix(key, "CHATKEEPER_") || strings.HasPrefix(key, "SLACK_") || strings.HasPrefix(key, "THREADKEEP_") || key == "HOME" {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	// HOME is the fresh home too: the desktop archive folder (~/ChatKeeper) must
	// not reuse archives left by earlier runs, whose synthetic timestamps repeat.
	cmd.Env = append(cmd.Env, "CK_HARNESS_CHILD=1", "CHATKEEPER_HOME="+h.home, "HOME="+h.home)
	if name := os.Getenv("CK_HARNESS_APPLOG"); name != "" {
		cmd.Env = append(cmd.Env, "CK_HARNESS_APPLOG="+name)
	}
	if h.proxy != nil {
		cmd.Env = append(cmd.Env, "CK_HARNESS_PROXY="+h.proxy.URL)
	}
	cmd.Stderr = io.Discard
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	if e = cmd.Start(); e != nil {
		return e
	}
	h.process = cmd
	ready := make(chan map[string]string, 1)
	go func() {
		s := bufio.NewScanner(stdout)
		if s.Scan() {
			var m map[string]string
			if json.Unmarshal(s.Bytes(), &m) == nil {
				ready <- m
				return
			}
		}
		ready <- nil
	}()
	select {
	case m := <-ready:
		if m == nil {
			return errors.New("app process failed")
		}
		if m["error"] != "" {
			return errors.New(m["error"])
		}
		h.base = m["base"]
		return chromedp.Do(h.ctx, chromedp.Navigate(m["launch"]))
	case <-time.After(20 * time.Second):
		h.stop()
		return fmt.Errorf("app process startup timeout")
	}
}
func (h *harness) stop() {
	if h.process != nil {
		_ = h.process.Process.Kill()
		_ = h.process.Wait()
		h.process = nil
	}
}

func (h *harness) proxyHandler(w http.ResponseWriter, r *http.Request) {

	upstream := r.Header.Get("X-CK-Upstream-Host")
	if upstream != "slack.com" && !strings.HasSuffix(upstream, ".slack.com") {
		http.Error(w, "unexpected upstream", 400)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	timestamp := ""
	h.trace(method, r.Header.Get("Authorization"))
	if isMutation(method) {
		body, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if e != nil || len(body) > 1<<20 {
			h.safetyFailures.Add(1)
			http.Error(w, "request unreadable", 400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		args, e := decodeArgs(body, r.Header.Get("Content-Type"))
		if e != nil || r.URL.RawQuery != "" {
			h.safetyFailures.Add(1)
			http.Error(w, "invalid mutation request", http.StatusBadRequest)
			return
		}
		channel := args["channel"]
		if !h.allowedMutation(method, channel) {
			h.safetyFailures.Add(1)
			http.Error(w, "Slack mutation outside authorized channel", http.StatusForbidden)
			return
		}
		if method == "chat.delete" {
			timestamp = args["ts"]
			h.traceMu.Lock()
			if h.deleteCalls == nil {
				h.deleteCalls = map[string]int{}
			}
			h.deleteCalls[timestamp]++
			if h.deleteAt == nil {
				h.deleteAt = map[string]time.Time{}
			}
			if _, ok := h.deleteAt[timestamp]; !ok {
				h.deleteAt[timestamp] = time.Now()
			}
			h.traceMu.Unlock()
		}
	}
	fault := h.fault.Load()
	credential := r.Header.Get("Authorization")
	if fault == 1 && credential == "Bearer "+h.bot || fault == 2 && credential == "Bearer "+h.user {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":false,"error":"token_revoked"}`)
		return
	}
	if fault == 3 && strings.Contains(r.URL.Path, "conversations.") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":false,"error":"not_in_channel"}`)
		return
	}

	transport := h.client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			c := p.Out
			c.URL.Scheme = "https"
			c.URL.Host = upstream
			c.Host = upstream
			c.Header.Del("X-CK-Upstream-Host")
			// Let the transport negotiate and undo compression itself: a
			// forwarded Accept-Encoding hands ModifyResponse a gzip body, so
			// live posts were never tracked and cleanup left them behind.
			c.Header.Del("Accept-Encoding")
		},
		Transport: transport,
		ModifyResponse: func(r *http.Response) error {
			if method == "chat.postMessage" && r.StatusCode == http.StatusOK {
				body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				if err != nil {
					return err
				}
				_ = r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(body))
				var reply apiReply
				if json.Unmarshal(body, &reply) == nil && reply.OK && reply.TS != "" {
					h.trackPost(reply.TS, strings.TrimPrefix(credential, "Bearer "))
				}
			}
			if r.StatusCode == http.StatusSwitchingProtocols {
				h.socketConnections.Add(1)
			}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	proxy.ServeHTTP(w, r)
}

func isMutation(method string) bool {
	switch method {
	case "chat.delete", "chat.postMessage", "reactions.add", "reactions.remove", "conversations.join":
		return true
	}
	return false
}
func (h *harness) allowedMutation(method, channel string) bool {
	return channel != "" && (channel == h.channel || (method == "conversations.join" && h.secondJoin.Load() && h.secondChannel != "" && channel == h.secondChannel))
}

// trace appends one line for each call the app makes to the file named by
// CK_HARNESS_TRACE: the time, the task under way, whose token it was and the
// method. It is how a late save or delete is traced to the calls behind it.
// No token and no argument is written.
func (h *harness) trace(method, credential string) {
	file := os.Getenv("CK_HARNESS_TRACE")
	if file == "" {
		return
	}
	who := "other"
	switch credential {
	case "Bearer " + h.bot:
		who = "bot"
	case "Bearer " + h.user:
		who = "user"
	}
	task, _ := h.tracing.Load().(string)
	h.traceMu.Lock()
	defer h.traceMu.Unlock()
	if f, e := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); e == nil {
		fmt.Fprintf(f, "%s %s %s %s\n", time.Now().Format("15:04:05.000"), task, who, method)
		_ = f.Close()
	}
}
