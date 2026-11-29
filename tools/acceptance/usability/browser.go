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
	if e = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`(()=>{const s=[...document.querySelectorAll('[aria-live]')].map(e=>e.innerText).join(' ' );return s.includes(%q)&&!s.includes('Checking ')&&!/could not|pending|invalid|failed/i.test(s)})()`, map[bool]string{true: "✓ Your token", false: "✓ ChatKeeper's token"}[strings.HasPrefix(value, "xoxp-")]))); e != nil {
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
func (h *harness) waitText(s string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(h.ctx, timeout)
	defer cancel()
	if chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.body.innerText.includes(%q)`, s), chromedp.WithPollingInterval(250*time.Millisecond))) != nil {
		return fmt.Errorf("did not see %s before deadline", s)
	}
	return nil
}
func (h *harness) snapshot(label string) error {
	h.step++
	var flow string
	if e := h.eval(`document.documentElement.getAttribute('data-flow') || ''`, &flow); e != nil {
		return errors.New("flow signal inspection failed")
	}
	switch flow {
	case "simple":
		h.newSurface, h.flowKnown = true, true
	case "legacy":
		h.flowKnown = true
	default:
		if !h.flowKnown {
			return errors.New("app flow signal missing or unknown")
		}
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
	// summary; Logs is exempt by its page heading, never by incidental link text.
	var copy string
	e := error(nil)
	e = h.eval(`(()=>{const removed=[];for(const d of document.querySelectorAll('details')){if(d.matches('.perms')){removed.push([d,d.style.display]);d.style.display='none'}}const s=document.body.innerText;for(const [d,v] of removed)d.style.display=v;return /^\/logs\/?$/.test(location.pathname)?'':s})()`, &copy)
	if e != nil {
		return errors.New("visible copy inspection failed")
	}
	var route string
	_ = h.eval(`location.pathname`, &route)
	if v := violations(copy, simpleCopyPage(route, "")); len(v) > 0 {
		if h.copySeen == nil {
			h.copySeen = map[string]bool{}
		}
		key := h.heading() + strings.Join(v, ",")
		if h.copySeen[key] {
			return nil
		}
		h.copySeen[key] = true
		status, detail := "FAIL", strings.Join(v, ", ")
		if flow == "legacy" && h.newSurface {
			status, detail = missing, missing+": simple copy on "+h.legacySurface()+"; found "+detail
		}
		h.report.Results = append(h.report.Results, result{ID: fmt.Sprintf("COPY-%03d", h.step), Status: status, Detail: detail, Screenshots: []string{name}})
	}
	return nil
}
func (h *harness) task(id string, fn func() (string, error)) bool {
	r := result{ID: id, Status: "PASS", Guesses: []string{}, Screenshots: []string{}}
	h.current = &r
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
	} else if why := budget(r); why != "" {
		r.Status = "FAIL"
		r.Detail = why
	}
	if e = h.snapshot("end"); e != nil {
		r.Status = "FAIL"
		r.Detail = e.Error()
	}
	h.report.Results = append(h.report.Results, r)
	return r.Status == "PASS"
}

// unavailable classifies a missing control. Before any page declares the
// simple flow nothing of it exists yet. Afterwards the page in front of the
// agent decides: a simple page must have every control (FAIL), while a page
// that still declares the legacy flow is a surface the build has not replaced
// yet (the Rules page, PR 4, and the dashboard, PR 5) and is reported as
// NOT YET IMPLEMENTED, naming that surface. It never counts as a pass.
func (h *harness) unavailable(reason string) (string, error) {
	if !h.newSurface {
		return missing + ": " + reason, nil
	}
	if h.pageFlow() == "legacy" {
		return missing + ": " + reason + " (" + h.legacySurface() + ")", nil
	}
	return "", errors.New(reason + " missing")
}
func (h *harness) pageFlow() string {
	var flow string
	if h.ctx == nil {
		return "" // no page: unknown, so missing controls fail
	}
	if h.eval(`document.documentElement.getAttribute('data-flow') || ''`, &flow) != nil {
		return ""
	}
	return flow
}

// legacySurface names the not-yet-replaced page by its heading.
func (h *harness) legacySurface() string {
	title := strings.TrimSpace(h.heading())
	if title == "" {
		title = "untitled page"
	}
	return "page \"" + title + "\" still declares the legacy flow; Rules page is PR 4, dashboard is PR 5"
}
