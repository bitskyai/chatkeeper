package slack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type memVault struct {
	mu sync.Mutex
	m  map[string]string
	// failDelete makes Delete fail while set.
	failDelete bool
}

func (v *memVault) List(prefix string) ([]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := []string{}
	for k := range v.m {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (v *memVault) Get(name string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.m[name], nil
}
func (v *memVault) Set(name, value string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.m[name] = value
	return nil
}
func (v *memVault) Delete(name string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.failDelete {
		return errors.New("delete failed")
	}
	delete(v.m, name)
	return nil
}

func exportStep(execution string) pluginapi.Message {
	return pluginapi.Message{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionExportThread}, "inputs": map[string]any{"message_link": "https://team.slack.com/archives/CFIXTURE/p1000000000000001?thread_ts=1000000000.000001", "user_id": "UOWNER", "format": "markdown"}, "function_execution_id": execution, "workflow_execution_id": "Wx" + execution, "bot_access_token": "xwfp-synthetic"}
}

func clickPayload(nonce, ts, action string) map[string]any {
	return map[string]any{"type": "block_actions", "team": map[string]any{"id": "TFIXTURE"}, "user": map[string]any{"id": "UOWNER"}, "container": map[string]any{"channel_id": "DFIXTURE", "message_ts": ts}, "actions": []any{map[string]any{"action_id": action, "value": nonce}}}
}

// startSocket runs s.Start against the fake until the test ends.
func startSocket(t *testing.T, fake *slacktest.Server, s *Session) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx, func(pluginapi.Event) bool { return false }) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("socket did not stop")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for !fake.Connected() {
		if time.Now().After(deadline) {
			t.Fatal("socket never connected")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// An acknowledged Confirm click is handled even when every step worker is
// busy: clicks have their own queue and are never dropped.
func TestConfirmClickRunsWhenStepPoolFull(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d}
	s.functionExecuted(context.Background(), exportStep("FxSaturated"))
	nonce, ts := lastConfirmation(t, fake)
	s.initSteps()
	for i := 0; i < maxStepJobs; i++ {
		s.steps <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxStepJobs; i++ {
			<-s.steps
		}
	})
	startSocket(t, fake, s)
	// A foreign click and a duplicate must not crowd out the real one.
	fake.EmitInteractive(clickPayload("00000000000000000000000000000000", ts, confirmAction))
	fake.EmitInteractive(clickPayload(nonce, ts, confirmAction))
	fake.EmitInteractive(clickPayload(nonce, ts, confirmAction))
	c := waitCompletion(t, fake, "FxSaturated")
	if c.Method != "functions.completeSuccess" || c.Token != "xwfp-synthetic" {
		t.Fatal("click under a full pool", c.Method, c.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(fake.Completions()); n != 1 {
		t.Fatal("duplicate click completed the step again", n)
	}
}

// A restart with a saved confirmation followed at once by a new step keeps
// both: recovery finishes before the reader accepts the new event, so its
// save cannot overwrite the record not yet loaded. The saved workflow token
// comes back from the vault (sealed, never in the state file) and is deleted
// once the step completes.
func TestRestartRecoveryBeforeNewEvents(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	vault := &memVault{m: map[string]string{}}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	session := func() *Session {
		return &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, stateDir: dir, vault: vault}
	}
	session().functionExecuted(context.Background(), exportStep("FxOld"))
	oldNonce, oldTS := lastConfirmation(t, fake)
	file := filepath.Join(dir, pendingFile)
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "FxOld") || strings.Contains(string(b), "xwfp-") {
		t.Fatal("saved record", string(b))
	}
	sealed, _ := vault.Get(tokenName("TFIXTURE", oldNonce))
	if sealed == "" || strings.Contains(sealed, "xwfp") {
		t.Fatal("workflow token not sealed in the vault", sealed)
	}

	restartPending(t)
	s := session()
	startSocket(t, fake, s)
	fake.Emit("TFIXTURE", exportStep("FxNew"))
	newNonce, _ := lastConfirmation(t, fake)
	if newNonce == oldNonce {
		deadline := time.Now().Add(5 * time.Second)
		for newNonce == oldNonce && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			newNonce, _ = lastConfirmation(t, fake)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(file)
		if strings.Contains(string(b), "FxOld") && strings.Contains(string(b), "FxNew") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a record was lost across the restart", string(b))
		}
		time.Sleep(10 * time.Millisecond)
	}
	fake.EmitInteractive(clickPayload(oldNonce, oldTS, confirmAction))
	c := waitCompletion(t, fake, "FxOld")
	if c.Method != "functions.completeSuccess" || c.Token != "xwfp-synthetic" {
		t.Fatal("recovered step", c.Method, c.Token, c.Body)
	}
	if v, _ := vault.Get(tokenName("TFIXTURE", oldNonce)); v != "" {
		t.Fatal("workflow token kept after completion")
	}
	if v, _ := vault.Get(tokenName("TFIXTURE", newNonce)); v == "" {
		t.Fatal("waiting step's token missing")
	}
}

func TestSealedTokenBoundToBotAndExecution(t *testing.T) {
	sealed, e := sealToken("xoxb-synthetic", "FxSeal", "xwfp-synthetic")
	if e != nil {
		t.Fatal(e)
	}
	if v, ok := openToken("xoxb-synthetic", "FxSeal", sealed); !ok || v != "xwfp-synthetic" {
		t.Fatal("round trip", v, ok)
	}
	if _, ok := openToken("xoxb-other", "FxSeal", sealed); ok {
		t.Fatal("opened with another bot token")
	}
	if _, ok := openToken("xoxb-synthetic", "FxOther", sealed); ok {
		t.Fatal("opened for another execution")
	}
}

// A workflow token Slack rejects falls back to the bot token once.
func TestCompletionFallsBackToBotToken(t *testing.T) {
	fake := slacktest.New(t)
	fake.RejectToken("xwfp-synthetic", "token_expired")
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE"}
	s.stepCompleter("FxFallback", "xwfp-synthetic")(context.Background(), pluginapi.ActionResult{}, nil)
	cs := fake.Completions()
	if len(cs) != 2 || cs[0].Token != "xwfp-synthetic" || cs[1].Token != "xoxb-synthetic" {
		t.Fatal("fallback", cs)
	}
}

func vaultNames(v *memVault) int { n, _ := v.List(tokenPrefix("TFIXTURE")); return len(n) }

// Crash after the token was sealed but before the record was saved: the
// restart finds a token with no live record and deletes it, and keeps the
// token of a record that is live.
func TestReconcileOrphanFromCrashBeforeSave(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	vault := &memVault{m: map[string]string{}}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	session := func() *Session {
		return &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, stateDir: dir, vault: vault}
	}
	session().functionExecuted(context.Background(), exportStep("FxLive"))
	liveNonce, _ := lastConfirmation(t, fake)
	orphan := sealOrFail(t, "FxCrash")
	vault.m[tokenName("TFIXTURE", "0123456789abcdef0123456789abcdef")] = orphan
	vault.m["unrelated"] = "keep"

	restartPending(t)
	session().recoverPending(context.Background())
	if v, _ := vault.Get(tokenName("TFIXTURE", "0123456789abcdef0123456789abcdef")); v != "" {
		t.Fatal("orphan token kept after restart")
	}
	if v, _ := vault.Get(tokenName("TFIXTURE", liveNonce)); v == "" {
		t.Fatal("live step's token deleted")
	}
	if vault.m["unrelated"] != "keep" {
		t.Fatal("reconcile touched a key outside the prefix")
	}
}

// Crash between removing the record and deleting the token (state has no
// record, vault still has the token), and a delete that fails: the token is
// removed by the next sweep.
func TestReconcileRetriesFailedDelete(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	vault := &memVault{m: map[string]string{}}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, stateDir: dir, vault: vault}
	s.functionExecuted(context.Background(), exportStep("FxDel"))
	nonce, ts := lastConfirmation(t, fake)
	vault.mu.Lock()
	vault.failDelete = true
	vault.mu.Unlock()
	startSocket(t, fake, s)
	fake.EmitInteractive(clickPayload(nonce, ts, cancelAction))
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending.Lock()
		gone := pending.m[nonce] == nil
		pending.Unlock()
		if gone || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if vaultNames(vault) != 1 {
		t.Fatal("expected the token to survive the failed delete", vaultNames(vault))
	}
	s.reconcileTokens()
	if vaultNames(vault) != 1 {
		t.Fatal("sweep deleted despite failing delete")
	}
	vault.mu.Lock()
	vault.failDelete = false
	vault.mu.Unlock()
	s.reconcileTokens()
	if vaultNames(vault) != 0 {
		t.Fatal("sweep did not remove the orphan once delete works")
	}
}

func sealOrFail(t *testing.T, execution string) string {
	t.Helper()
	sealed, e := sealToken("xoxb-synthetic", execution, "xwfp-synthetic")
	if e != nil {
		t.Fatal(e)
	}
	return sealed
}

func newSess(fake *slacktest.Server, team, dir string, v pluginapi.Vault, d pluginapi.ActionDispatcher) *Session {
	return &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: team, appToken: "xapp-synthetic", actions: d, stateDir: dir, vault: v}
}

// An unreadable pending file leaves the records unknown: the sweep deletes
// nothing, keeps retrying the load, and once the file is readable removes
// only true orphans.
func TestSweepWaitsForReadablePendingFile(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	vault := &memVault{m: map[string]string{}}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	newSess(fake, "TFIXTURE", dir, vault, d).functionExecuted(context.Background(), exportStep("FxRead"))
	liveNonce, _ := lastConfirmation(t, fake)
	file := filepath.Join(dir, pendingFile)
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	orphanName := tokenName("TFIXTURE", "0123456789abcdef0123456789abcdef")
	vault.m[orphanName] = sealOrFail(t, "FxCrash")

	// Restart with a pending file that cannot be read (a directory).
	restartPending(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	s := newSess(fake, "TFIXTURE", dir, vault, d)
	s.recoverPending(context.Background())
	s.reconcileTokens()
	s.recoverPending(context.Background()) // the sweep tick retries the load
	s.reconcileTokens()
	if vaultNames(vault) != 2 {
		t.Fatal("tokens deleted while the pending file was unreadable", vaultNames(vault))
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	s.recoverPending(context.Background())
	s.reconcileTokens()
	if _, ok := vault.m[orphanName]; ok {
		t.Fatal("orphan kept after recovery")
	}
	if v, _ := vault.Get(tokenName("TFIXTURE", liveNonce)); v == "" {
		t.Fatal("live token deleted")
	}
}

// Two workspaces share the vault and the pending map: A's startup and sweep
// never touch B's tokens, whether B has not recovered yet or its file is
// unreadable.
func TestReconcileScopedPerWorkspace(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	root := t.TempDir()
	dirA, dirB := filepath.Join(root, "a"), filepath.Join(root, "b")
	vault := &memVault{m: map[string]string{}}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	bName := tokenName("TWORKB", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	vault.m[bName] = sealOrFail(t, "FxB")
	aOrphan := tokenName("TFIXTURE", "0123456789abcdef0123456789abcdef")
	vault.m[aOrphan] = sealOrFail(t, "FxA")

	a := newSess(fake, "TFIXTURE", dirA, vault, d)
	b := newSess(fake, "TWORKB", dirB, vault, d)
	a.recoverPending(context.Background())
	a.reconcileTokens()
	a.reconcileTokens()
	if _, ok := vault.m[aOrphan]; ok {
		t.Fatal("A's own orphan kept")
	}
	if _, ok := vault.m[bName]; !ok {
		t.Fatal("A's reconcile deleted B's token before B recovered")
	}

	// B's file exists but is unreadable: B's sweep keeps its tokens too.
	if err := os.MkdirAll(filepath.Join(dirB, pendingFile), 0o700); err != nil {
		t.Fatal(err)
	}
	b.recoverPending(context.Background())
	b.reconcileTokens()
	a.reconcileTokens()
	if _, ok := vault.m[bName]; !ok {
		t.Fatal("token of a workspace with an unreadable file deleted")
	}
}

// A Set that lands between listing and the pending record (the sealMu
// window) must not be swept: the sweep waits for sealing to finish.
func TestSweepWaitsForSealingWindow(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	inner := &memVault{m: map[string]string{}}
	v := &gateVault{memVault: inner, inSet: make(chan struct{}), release: make(chan struct{})}
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	s := newSess(fake, "TFIXTURE", dir, v, d)
	s.recoverPending(context.Background())

	done := make(chan struct{})
	go func() {
		s.functionExecuted(context.Background(), exportStep("FxWin"))
		close(done)
	}()
	<-v.inSet // token is being sealed; no pending record exists yet
	swept := make(chan struct{})
	go func() { s.reconcileTokens(); close(swept) }()
	select {
	case <-swept:
		t.Fatal("sweep ran inside the sealing window")
	case <-time.After(100 * time.Millisecond):
	}
	close(v.release)
	<-done
	<-swept
	if vaultNames(inner) != 1 {
		t.Fatal("sealed token of a step being confirmed was swept", vaultNames(inner))
	}
}

// gateVault blocks Set until released, signalling when it is entered.
type gateVault struct {
	*memVault
	inSet   chan struct{}
	release chan struct{}
}

func (g *gateVault) Set(name, value string) error {
	close(g.inSet)
	<-g.release
	return g.memVault.Set(name, value)
}

// While the saved confirmations cannot be read, a new confirmation fails
// closed: the file is left as it was and no vault token is deleted.
func TestUnreadablePendingFileFailsNewConfirmation(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t) })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	if e := os.MkdirAll(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(dir, pendingFile)
	bad := []byte(`{"pending": [ not json`)
	if e := os.WriteFile(file, bad, 0o600); e != nil {
		t.Fatal(e)
	}
	vault := &memVault{m: map[string]string{}}
	existing := tokenName("TFIXTURE", "0123456789abcdef0123456789abcdef")
	vault.m[existing] = sealOrFail(t, "FxSaved")
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, stateDir: dir, vault: vault}
	s.functionExecuted(context.Background(), exportStep("FxNew"))
	c := waitCompletion(t, fake, "FxNew")
	if c.Method != "functions.completeError" || !strings.Contains(fmt.Sprint(c.Body), "can't read the confirmations it saved earlier") {
		t.Fatal("step not failed closed", c.Method, c.Body)
	}
	if b, _ := os.ReadFile(file); string(b) != string(bad) {
		t.Fatal("unreadable file was changed", string(b))
	}
	s.reconcileTokens()
	if v, _ := vault.Get(existing); v == "" {
		t.Fatal("a saved step's token was deleted")
	}
	if len(vault.m) != 1 {
		t.Fatal("a new token was stored", len(vault.m))
	}
}
