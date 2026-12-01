//go:build !noslack

// Command usability runs the simple-setup acceptance script against a fresh app.
package main

import (
	"context"

	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/bitskyai/chatkeeper/internal/plugins/all"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"

	"github.com/chromedp/chromedp"
)

type harness struct {
	ctx                                               context.Context
	home, out, base                                   string
	process                                           *exec.Cmd
	proxy                                             *httptest.Server
	client                                            *http.Client
	fake                                              *slacktest.Server
	bot, user, second, independent, appToken, channel string
	report                                            report
	current                                           *result
	step                                              int
	seenScreens                                       map[string]bool
	baseline                                          []message
	lastDeleted                                       []message
	copySeen                                          map[string]bool
	fault                                             atomic.Int32
	traceMu                                           sync.Mutex
	deleteCalls                                       map[string]int
	deleteAt                                          map[string]time.Time
	refSeq                                            int
	configured                                        bool
	instant                                           bool
	socketConnections                                 atomic.Int64
	secondChannel                                     string
	safetyFailures                                    atomic.Int64
	secondJoin                                        atomic.Bool
	postsMu                                           sync.Mutex
	posts                                             []postedMessage
	newSurface, flowKnown                             bool
	// tracing is the id of the task under way, for trace (process.go).
	tracing atomic.Value
}

func main() {
	if os.Getenv("CK_HARNESS_CHILD") == "1" {
		childMain()
		return
	}
	os.Exit(run())
}
func run() int {
	fake := flag.Bool("fake", false, "use the synthetic API")
	live := flag.Bool("live", false, "use a disposable Slack channel (posts and deletes test threads)")
	out := flag.String("out", "acceptance/usability", "artifact directory")
	strict := flag.Bool("strict", false, "fail on incomplete acceptance as well as failures")
	flag.Parse()
	if *fake == *live {
		fmt.Fprintln(os.Stderr, "choose exactly one of -fake or -live")
		return 2
	}
	// Never print application logs, transport errors or token validation responses.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	home, e := os.MkdirTemp("", "chatkeeper-usability-")
	if e != nil {
		return 2
	}
	defer os.RemoveAll(home)
	if e = os.MkdirAll(*out, 0700); e != nil {
		return 2
	}
	// Keep the real UI on an ephemeral loopback server with its real runtime.

	h := &harness{home: home, out: *out, client: &http.Client{Timeout: 20 * time.Second}}
	h.report.Mode = "live"
	if *fake {
		h.report.Mode = "fake"
		h.fake = slacktest.NewServer()
		defer h.fake.Close()
		h.client = h.fake.Client()
		h.bot = "xoxb-synthetic"
		h.user = "xoxp-synthetic"
		h.second = "xoxp-second-synthetic"
		h.independent = "xoxp-observer-synthetic"
		h.channel = "CFIXTURE"
		h.appToken = "xapp-synthetic"
		// The fake lists COTHER ("other-channel") as a public channel the
		// bot has not joined: T5's additional channel.
		h.secondChannel = "COTHER"
		h.configureFake()
	} else {
		h.bot = os.Getenv("CK_BOT_TOKEN")
		h.user = os.Getenv("CK_USER_TOKEN")
		h.second = os.Getenv("CK_SECOND_USER_TOKEN")
		h.independent = os.Getenv("CK_INDEPENDENT_TOKEN")
		h.appToken = os.Getenv("CK_APP_TOKEN")
		h.channel = os.Getenv("CK_CHANNEL")
		h.secondChannel = os.Getenv("CK_SECOND_CHANNEL")
		if h.bot == "" || h.user == "" || h.second == "" || h.independent == "" || h.channel == "" || h.independent == h.bot || h.independent == h.user || h.independent == h.second {
			fmt.Fprintln(os.Stderr, "live mode requires distinct CK_INDEPENDENT_TOKEN and CK_BOT_TOKEN, CK_USER_TOKEN, CK_SECOND_USER_TOKEN, CK_CHANNEL")
			return 2
		}
	}
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.Env("TMPDIR=/tmp"), chromedp.WindowSize(1280, 900))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	// Every task of the redesign runs here, T1 to T22: about 40 minutes on
	// a quiet machine, so the limit leaves room for a busy one.
	h.ctx, cancel = context.WithTimeout(ctx, 90*time.Minute)
	defer cancel()
	defer func() {
		h.stop()
		h.cleanup()
		if h.proxy != nil {
			h.proxy.Close()
		}
	}()
	if e = h.start(); e != nil {
		fmt.Fprintln(os.Stderr, "could not start acceptance app:", redact(e.Error()))
		return 2
	}
	if h.accounts() != nil {
		h.task("ACCOUNTS", func() (string, error) {
			return "", fmt.Errorf("test account roles or independent API access unavailable")
		})
	} else {
		h.tasks()
	}
	h.stop()
	h.cleanup()
	if h.safetyFailures.Load() > 0 {
		h.report.Results = append(h.report.Results, result{ID: "SAFETY", Status: "FAIL", Detail: "Blocked Slack mutation outside authorized channels"})
	}
	if e = h.report.write(*out); e != nil {
		fmt.Fprintln(os.Stderr, "could not write artifacts")
		return 2
	}
	failed, incomplete := 0, 0
	for _, r := range h.report.Results {
		if r.Status == "FAIL" {
			failed++
		}
		if r.Status == missing {
			incomplete++
		}
	}
	fmt.Printf("%s: %d failed, %d NOT YET IMPLEMENTED; report: %s\n", h.report.Mode, failed, incomplete, filepath.Join(*out, "report.md"))
	if failed > 0 || (*strict && incomplete > 0) {
		return 1
	}
	return 0
}
