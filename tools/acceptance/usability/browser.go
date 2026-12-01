//go:build !noslack

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

func capture[T any](dst *T, a chromedp.Action[T]) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		v, e := a(ctx, t)
		if e == nil {
			*dst = v
		}
		return e
	})
}
func (h *harness) eval(js string, dst *string) error {
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	return chromedp.Do(ctx, capture(dst, chromedp.Evaluate[string](js)))
}

// The DOM is inspected only through visible text and accessible names. IDs,
// CSS classes, field names, URL structure and element positions are not selectors.
const semantics = `
const visible=e=>!!(e.getClientRects().length)&&getComputedStyle(e).visibility!=='hidden';
const name=e=>(e.getAttribute('aria-label')||(e.getAttribute('aria-labelledby')||'').split(/\s+/).map(id=>document.getElementById(id)?.textContent||'').join(' ').trim()||[...(e.labels||[])].map(l=>l.innerText).join(' ')||e.innerText||e.getAttribute('placeholder')||'').replace(/\s+/g,' ').trim();
const role=e=>e.getAttribute('role')||({A:'link',BUTTON:'button',SUMMARY:'button',TEXTAREA:'textbox',SELECT:'combobox'}[e.tagName])||(e.tagName==='INPUT'?(e.type==='checkbox'?'checkbox':e.type==='radio'?'radio':'textbox'):'');
const find=(r,n)=>{const es=[...document.querySelectorAll('a,button,summary,input,textarea,select,[role]')].filter(e=>visible(e)&&role(e)===r&&name(e).toLowerCase().includes(n.toLowerCase()));const exact=es.filter(e=>name(e).toLowerCase()===n.toLowerCase());return exact.length?exact:es};
`

func (h *harness) has(role, label string) bool {
	var v string
	e := h.eval(fmt.Sprintf(`(()=>{%s return String(find(%q,%q).length>0)})()`, semantics, role, label), &v)
	return e == nil && v == "true"
}
func (h *harness) click(role, label string) error {
	if strings.HasPrefix(label, "Help:") || label == "?" {
		return errors.New("documentation/help is forbidden")
	}
	var ok string
	e := h.eval(fmt.Sprintf(`(()=>{%s const es=find(%q,%q);if(es.length!==1||es[0].disabled)return 'unavailable';es[0].click();return 'ok'})()`, semantics, role, label), &ok)
	if e != nil {
		return errors.New("browser click failed")
	}
	if ok != "ok" {
		return fmt.Errorf("missing or ambiguous %s: %s", role, label)
	}
	h.current.Clicks++
	if e = h.pause(150 * time.Millisecond); e != nil {
		return e
	}
	return h.snapshot("click")
}
func (h *harness) paste(label, value string) error {
	// Dispatch the same input event as a paste. No keys, form mutation or hidden
	// credential fields are used. The screenshot path always masks credential boxes.
	var ok string
	e := h.eval(fmt.Sprintf(`(()=>{%s const es=find('textbox',%q);if(es.length!==1)return 'unavailable';const e=es[0];e.focus();e.value=%q;e.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertFromPaste',data:%q}));return 'ok'})()`, semantics, label, value, value), &ok)
	if e != nil || ok != "ok" {
		return errors.New("token paste box unavailable")
	}
	h.current.Pastes++
	ctx, cancel := context.WithTimeout(h.ctx, 3*time.Second)
	defer cancel()
	if e = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`(()=>{const s=[...document.querySelectorAll('[aria-live]')].map(e=>e.innerText).join(' ' );return s.includes(%q)&&!s.includes('Checking ')&&!/could not|pending|invalid|failed/i.test(s)})()`, map[bool]string{true: "✓ You", false: "✓ ChatKeeper"}[strings.HasPrefix(value, "xoxp-")]))); e != nil {
		return errors.New("token feedback did not arrive within 3 seconds")
	}
	return h.snapshot("paste")
}
func (h *harness) text() string {
	var s string
	if h.eval(`document.body.innerText`, &s) != nil {
		return ""
	}
	return s
}

// waitText waits up to timeout. (The poll's own limit is 30 seconds unless
// it is told otherwise, so a longer wait used to end early.)
func (h *harness) waitText(s string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(h.ctx, timeout)
	defer cancel()
	if chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.body.innerText.includes(%q)`, s), chromedp.WithPollingInterval(250*time.Millisecond), chromedp.WithPollingTimeout(timeout))) != nil {
		return fmt.Errorf("did not see %s before deadline", s)
	}
	return nil
}
func (h *harness) snapshot(label string) error {
	h.step++
	var flow string
	// A click that opens the next screen can leave the old page's context
	// gone for a moment; the signal is read again until the new page is there.
	for deadline := time.Now().Add(5 * time.Second); ; {
		e := h.eval(`document.documentElement.getAttribute('data-flow') || ''`, &flow)
		if e == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("flow signal inspection failed: %w", e)
		}
		if e = h.pause(200 * time.Millisecond); e != nil {
			return e
		}
	}
	// "simple" is the only flow there is. No other value is accepted, so a
	// page cannot soften a finding by declaring something else.
	if flow == "simple" {
		h.newSurface, h.flowKnown = true, true
	} else if !h.flowKnown {
		return errors.New("app flow signal missing or unknown")
	}
	if title := h.heading(); title != "" && !h.seenScreens[title] {
		h.seenScreens[title] = true
		h.current.Screens++
	}
	// Mask all input contents and token-shaped text in a temporary overlay-free
	// style/text pass; restore before continuing so observation cannot alter flow.
	js := `(()=>{window.__ckmasked=[];for(const e of document.querySelectorAll('input,textarea')){window.__ckmasked.push([e,e.style.webkitTextSecurity]);e.style.webkitTextSecurity='disc'}const w=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);window.__cktexts=[];while(w.nextNode()){const n=w.currentNode;if(/(?:xox[bpars]-|xapp-)[A-Za-z0-9_-]+/.test(n.textContent)){window.__cktexts.push([n,n.textContent]);n.textContent=n.textContent.replace(/(?:xox[bpars]-|xapp-)[A-Za-z0-9_-]+/g,'[REDACTED]')}}return ''})()`
	var unused string
	if e := h.eval(js, &unused); e != nil {
		return errors.New("screenshot masking failed")
	}
	defer func() {
		_ = h.eval(`(()=>{for(const [e,s] of window.__ckmasked||[])e.style.webkitTextSecurity=s;for(const [e,s] of window.__cktexts||[])e.textContent=s;return ''})()`, &unused)
	}()
	var b []byte
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	if e := chromedp.Do(ctx, capture(&b, chromedp.CaptureScreenshot())); e != nil {
		return errors.New("screenshot failed")
	}
	name := fmt.Sprintf("%03d-%s-%s.png", h.step, h.current.ID, label)
	if e := os.WriteFile(filepath.Join(h.out, name), b, 0600); e != nil {
		return e
	}
	h.current.Screenshots = append(h.current.Screenshots, name)
	// Only visible copy is checked. Remove permission cards by their semantic
	// summary. Logs is the one page exempt from the check, and only by its
	// route (copyExempt): it shows the platform's own ids and words on purpose.
	var copy, route string
	if e := h.eval(`location.pathname`, &route); e != nil {
		return errors.New("route inspection failed")
	}
	if e := h.eval(`(()=>{const removed=[];for(const d of document.querySelectorAll('details')){if(d.matches('.perms')){removed.push([d,d.style.display]);d.style.display='none'}}const s=document.body.innerText;for(const [d,v] of removed)d.style.display=v;return s})()`, &copy); e != nil {
		return errors.New("visible copy inspection failed")
	}
	v := pageViolations(route, copy)
	if len(v) > 0 && !copyExempt(route) {
		if h.copySeen == nil {
			h.copySeen = map[string]bool{}
		}
		key := h.heading() + strings.Join(v, ",")
		if h.copySeen[key] {
			return nil
		}
		h.copySeen[key] = true
		h.report.Results = append(h.report.Results, result{ID: fmt.Sprintf("COPY-%03d", h.step), Status: "FAIL", Detail: strings.Join(v, ", "), Screenshots: []string{name}})
	}
	return nil
}
func (h *harness) task(id string, fn func() (string, error)) bool {
	r := result{ID: id, Status: "PASS", Guesses: []string{}, Screenshots: []string{}}
	h.current = &r
	h.tracing.Store(id)
	h.seenScreens = map[string]bool{}
	start := time.Now()
	detail, e := fn()
	r.Seconds = time.Since(start).Seconds()
	r.Detail = detail
	if e != nil {
		r.Status = "FAIL"
		r.Detail = e.Error()
		if strings.HasPrefix(r.Detail, missing) {
			r.Status = missing
		}
	} else if strings.HasPrefix(detail, missing) {
		r.Status = missing
	} else if reason, ok := strings.CutPrefix(detail, deferredPrefix); ok {
		r.Status, r.Detail = deferred, reason
	} else if why := budget(r); why != "" {
		r.Status = "FAIL"
		r.Detail = why
	}
	if e = h.snapshot("end"); e != nil {
		r.Status = "FAIL"
		r.Detail = e.Error()
	}
	h.report.Results = append(h.report.Results, r)
	// One line per task as it ends: a run takes most of an hour, and its
	// report is written only at the end.
	fmt.Fprintf(os.Stderr, "%s %s %s %.0fs %s\n", time.Now().Format("15:04:05"), r.ID, r.Status, r.Seconds, redact(r.Detail))
	return r.Status == "PASS"
}

// unavailable classifies a missing control. Before any page declares the
// simple flow nothing of it exists yet (NOT YET IMPLEMENTED, never a pass).
// Once one has, every control must be there: a missing one is a FAIL,
// whatever the page in front of the agent declares.
func (h *harness) unavailable(reason string) (string, error) {
	if !h.newSurface {
		return missing + ": " + reason, nil
	}
	return "", errors.New(reason + " missing")
}
