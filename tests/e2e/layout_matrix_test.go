//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/css"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

type layoutPage struct {
	path string
	name string
}

type layoutViewport struct {
	width  int
	height int
}

type layoutAudit struct {
	Problems []string `json:"problems"`
	CLS      float64  `json:"cls"`
	Width    int      `json:"width"`
	Scroll   int      `json:"scroll"`
}

type galleryInteractionTarget struct {
	ID   int    `json:"id"`
	Kind string `json:"kind"`
}

func runCDP(ctx context.Context, action func(context.Context) error) error {
	return chromedp.Run(ctx, chromedp.ActionFunc(action))
}

const browserLayoutAudit = `(() => {
  const problems = [];
  document.documentElement.style.setProperty('overflow-x', 'visible', 'important');
  document.body.style.setProperty('overflow-x', 'visible', 'important');
  const visible = (element) => {
    const style = getComputedStyle(element);
    const rect = element.getBoundingClientRect();
    if (element.matches('.nav-checkbox')) return false;
    if (element.closest('.visually-hidden, [aria-hidden="true"]')) return false;
    if (element.matches('.skip-link') && document.activeElement !== element) return false;
    return style.display !== 'none' && style.visibility !== 'hidden' && Number(style.opacity) !== 0 && rect.width > 0 && rect.height > 0;
  };
  const all = [...document.querySelectorAll('body *')];
  const overflows = all.filter((element) => {
    if (!visible(element) || element.matches('.skip-link')) return false;
    if (element.closest('.table-wrapper, .code-block, .copy-value, .monospace-data, .onion-address, .i2p-address')) return false;
    const rect = element.getBoundingClientRect();
    return rect.left < -1 || rect.right > window.innerWidth + 1;
  });
  if (document.documentElement.scrollWidth > window.innerWidth) problems.push('document horizontal overflow');
  for (const element of overflows.slice(0, 20)) problems.push('element outside viewport: ' + element.tagName.toLowerCase() + (element.className && typeof element.className === 'string' ? '.' + element.className.trim().replace(/\s+/g, '.') : ''));
  for (const select of document.querySelectorAll('select')) {
    if (!select.options.length || select.selectedIndex < 0) problems.push('select without an option or selected default');
  }
  const labelFor = (element) => {
    if (element.getAttribute('aria-label') || element.getAttribute('aria-labelledby')) return true;
    if (element.labels && element.labels.length) return true;
    return Boolean(element.closest('label'));
  };
  for (const control of document.querySelectorAll('input:not([type=hidden]), select, textarea')) {
    if (visible(control) && !labelFor(control)) problems.push('unlabeled form control: ' + control.tagName.toLowerCase());
  }
  const errorProbe = document.createElement('span');
  errorProbe.style.color = 'var(--color-error)';
  document.body.append(errorProbe);
  const errorColor = getComputedStyle(errorProbe).color;
  errorProbe.remove();
  for (const control of document.querySelectorAll('.input:not([aria-invalid="true"])')) {
    if (visible(control) && errorColor && getComputedStyle(control).borderColor === errorColor) problems.push('untouched control shows invalid styling');
  }
  for (const button of document.querySelectorAll('button')) {
    if (visible(button) && !button.getAttribute('aria-label') && !button.getAttribute('title') && !button.textContent.trim()) problems.push('button has no accessible name');
  }
  const rootStyle = getComputedStyle(document.documentElement);
  const space4 = parseFloat(rootStyle.fontSize) * parseFloat(rootStyle.getPropertyValue('--space-4'));
  for (const actions of document.querySelectorAll('.form-actions')) {
    const form = actions.closest('form');
    if (!form || !visible(actions)) continue;
    const previousControls = [...form.querySelectorAll('input:not([type=hidden]), select, textarea')].filter((control) => control.compareDocumentPosition(actions) & Node.DOCUMENT_POSITION_FOLLOWING && visible(control));
    const control = previousControls.at(-1);
    if (control && actions.getBoundingClientRect().top - control.getBoundingClientRect().bottom + 1 < space4) problems.push('form action is less than --space-4 below its last control');
  }
  for (const timestamp of document.querySelectorAll('time[datetime]')) {
    if (!visible(timestamp)) continue;
    const machine = timestamp.getAttribute('datetime') || '';
    const text = timestamp.textContent.trim();
    if (!text) problems.push('visible timestamp has no localized text');
    else if (!/^\d{4}-\d{2}-\d{2}$/.test(machine) && text === machine) problems.push('visible timestamp is rendered as its machine value');
  }
  const controls = [...document.querySelectorAll('a[href], button, input:not([type=hidden]), select, textarea, [role=switch], [role=radio], [role=tab]')].filter(visible);
  const minimum = window.innerWidth < 768 ? 44 : 24;
  for (const control of controls) {
    const target = control.matches('[role=switch], input[type=checkbox], input[type=radio]') ? control.closest('label') : control;
    const rect = target.getBoundingClientRect();
    if (rect.width + 1 < minimum || rect.height + 1 < minimum) problems.push('small interactive target: ' + (control.className || control.tagName.toLowerCase()) + ' ' + Math.round(rect.width) + 'x' + Math.round(rect.height));
  }
  for (const part of document.querySelectorAll('.toggle-track, .tile, .segmented-option')) {
    const rect = part.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) problems.push('collapsed custom control part: ' + part.className);
    const owner = part.closest('.toggle, .tile, .segmented-control');
    if (owner) {
      const outer = owner.getBoundingClientRect();
      if (rect.left < outer.left - 1 || rect.right > outer.right + 1 || rect.top < outer.top - 1 || rect.bottom > outer.bottom + 1) problems.push('custom control part escapes its owner: ' + part.className);
    }
  }
  const iconLimit = parseFloat(getComputedStyle(document.documentElement).fontSize) * 4;
  for (const icon of document.querySelectorAll('svg')) {
    if (icon.closest('.illustration')) continue;
    const rect = icon.getBoundingClientRect();
    if (rect.width > iconLimit + 1 || rect.height > iconLimit + 1) {
      problems.push('SVG exceeds icon-hero size: ' + Math.round(rect.width) + 'x' + Math.round(rect.height));
    }
  }
  const blockSelector = '.section-card, .form-actions';
  for (const parent of document.querySelectorAll('main, .section-card')) {
    const blocks = [...parent.children].filter((element) => element.matches(blockSelector) && visible(element));
    for (let index = 1; index < blocks.length; index++) {
      const previous = blocks[index - 1].getBoundingClientRect();
      const current = blocks[index].getBoundingClientRect();
      if (current.top - previous.bottom < 1) problems.push('adjacent page blocks touch or overlap');
    }
  }
  const textNodes = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const node = walker.currentNode;
    const text = node.nodeValue.trim();
    if (!text || !visible(node.parentElement) || node.parentElement.closest('.skip-link, .visually-hidden, .code-block')) continue;
    if ((/^[a-z][a-z0-9_-]*(\.[a-z0-9_-]+){1,}$/i.test(text) && !/^go\d+(?:\.\d+){2}$/i.test(text) && !/^(?:[a-z0-9]{56}\.onion|[a-z0-9-]+\.b32\.i2p)$/i.test(text)) || /\b(?:TODO|FIXME|PLACEHOLDER|Lorem ipsum)\b|\{\{[^}]+\}\}/i.test(text)) problems.push('raw translation key or placeholder: ' + text.slice(0, 100));
    const rect = document.createRange();
    rect.selectNodeContents(node);
    const measured = rect.getBoundingClientRect();
    const parent = node.parentElement.getBoundingClientRect();
    const box = {left:Math.max(measured.left,parent.left),top:Math.max(measured.top,parent.top),right:Math.min(measured.right,parent.right),bottom:Math.min(measured.bottom,parent.bottom)};
    box.width = Math.max(0,box.right-box.left);
    box.height = Math.max(0,box.bottom-box.top);
    if (box.width > 0 && box.height > 0) textNodes.push({node: node.parentElement, rect: box});
  }
  const interactive = controls.map((element) => ({node: element, rect: element.getBoundingClientRect()}));
  const candidates = [...textNodes, ...interactive];
  if (!document.querySelector('.gallery-preview')) {
    for (let left = 0; left < candidates.length; left++) {
      for (let right = left + 1; right < candidates.length; right++) {
        const a = candidates[left];
        const b = candidates[right];
        if (a.node === b.node || a.node.contains(b.node) || b.node.contains(a.node)) continue;
        if (a.node.closest('.cookie-banner, .update-banner, .nav-panel, .modal, dialog, [popover], .toast') || b.node.closest('.cookie-banner, .update-banner, .nav-panel, .modal, dialog, [popover], .toast')) continue;
        const overlapX = Math.min(a.rect.right, b.rect.right) - Math.max(a.rect.left, b.rect.left);
        const overlapY = Math.min(a.rect.bottom, b.rect.bottom) - Math.max(a.rect.top, b.rect.top);
        if (overlapX > 1 && overlapY > 1) {
          const describe = (element) => element.tagName.toLowerCase() + (typeof element.className === 'string' && element.className ? '.' + element.className.trim().replace(/\s+/g, '.') : '') + ' "' + element.textContent.trim().replace(/\s+/g, ' ').slice(0, 48) + '"';
          problems.push('overlapping text or interactive elements: ' + describe(a.node) + ' ' + [a.rect.left,a.rect.top,a.rect.right,a.rect.bottom].map(Math.round).join(',') + ' / ' + describe(b.node) + ' ' + [b.rect.left,b.rect.top,b.rect.right,b.rect.bottom].map(Math.round).join(','));
          left = candidates.length;
          break;
        }
      }
    }
  }
  return {problems, cls: window.__zipcodesCLS || 0, width: window.innerWidth, scroll: document.documentElement.scrollWidth};
})()`

func TestTier3LayoutAndContrastMatrix(t *testing.T) {
	base := strings.TrimRight(baseURL(t), "/")
	profileRoot := os.Getenv("E2E_CHROME_PROFILE")
	if profileRoot == "" {
		profileRoot = filepath.Join(os.TempDir(), "apimgr", "zipcodes-e2e-profile")
	}
	if err := os.MkdirAll(profileRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	profile, err := os.MkdirTemp(profileRoot, "layout-matrix-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) })
	allocator, cancelAllocator := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(os.Getenv("CHROME_BIN")),
		chromedp.UserDataDir(profile),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)...)
	defer cancelAllocator()
	browser, cancelBrowser := chromedp.NewContext(allocator)
	defer cancelBrowser()
	ctx, cancel := context.WithTimeout(browser, 25*time.Minute)
	defer cancel()
	if err := chromedp.Run(ctx, page.Enable(), network.Enable(), runtime.Enable()); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, network.SetExtraHTTPHeaders(network.Headers{"Accept": "text/html", "Authorization": "Bearer " + operatorToken(t)})); err != nil {
		t.Fatal(err)
	}
	axeScript, err := os.ReadFile("vendor/axe.min.js")
	if err != nil {
		t.Fatalf("read pinned axe-core: %v", err)
	}
	observer := `window.__zipcodesCLS = 0; try { new PerformanceObserver((list) => { for (const entry of list.getEntries()) if (!entry.hadRecentInput) window.__zipcodesCLS += entry.value; }).observe({type:'layout-shift', buffered:true}); } catch (_) {}; document.addEventListener('DOMContentLoaded', () => document.querySelectorAll('[data-gallery-indeterminate]').forEach((input) => { input.indeterminate = true; }));`
	if err := runCDP(ctx, func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(observer + string(axeScript)).Do(ctx)
		return err
	}); err != nil {
		t.Fatalf("install pinned browser audit scripts: %v", err)
	}
	var eventMu sync.Mutex
	var browserMessages []string
	chromedp.ListenTarget(ctx, func(event interface{}) {
		if called, ok := event.(*runtime.EventConsoleAPICalled); ok && (called.Type == "error" || called.Type == "warning") {
			parts := make([]string, 0, len(called.Args))
			for _, argument := range called.Args {
				parts = append(parts, fmt.Sprint(argument.Value))
			}
			eventMu.Lock()
			browserMessages = append(browserMessages, strings.Join(parts, " "))
			eventMu.Unlock()
		}
	})
	if err := runCDP(ctx, network.SetCookie("cookie_consent", "%7B%22essential%22%3Atrue%2C%22preferences%22%3Atrue%2C%22analytics%22%3Afalse%7D").WithURL(base).Do); err != nil {
		t.Fatal(err)
	}
	pages := []layoutPage{
		{path: "/", name: "home"}, {path: "/server", name: "server-root"}, {path: "/healthz", name: "health-root-alias"},
		{path: "/search", name: "search-empty"}, {path: "/search?q=90210", name: "search-result"},
		{path: "/server/about", name: "about"}, {path: "/server/help", name: "help"}, {path: "/server/help/mcp", name: "mcp-help"},
		{path: "/server/healthz", name: "health"}, {path: "/server/privacy", name: "privacy"}, {path: "/server/terms", name: "terms"},
		{path: "/server/security", name: "security"}, {path: "/server/security/policy", name: "security-policy"}, {path: "/server/security/thanks", name: "security-thanks"},
		{path: "/server/security/report/sec_0123456789abcdef", name: "security-report"}, {path: "/server/dpo", name: "dpo"},
		{path: "/server/contact", name: "contact"}, {path: "/server/contact?type=abuse", name: "contact-abuse"}, {path: "/server/contact?type=dmca", name: "contact-dmca"}, {path: "/server/contact?type=privacy", name: "contact-privacy"},
		{path: "/server/preferences", name: "preferences"}, {path: "/server/preferences/tokens", name: "tokens"}, {path: "/server/preferences/sync", name: "preference-sync"},
		{path: "/server/docs/swagger", name: "swagger"}, {path: "/server/docs/graphql", name: "graphiql"},
		{path: "/debug/components", name: "component-gallery"}, {path: "/this-route-does-not-exist", name: "error-404"}, {path: "/debug/error500", name: "error-500"},
	}
	matrixPages := []layoutPage{
		{path: "/", name: "home"}, {path: "/search?q=90210", name: "search-result"},
		{path: "/server/contact", name: "contact"},
		{path: "/server/docs/swagger", name: "swagger"}, {path: "/debug/components", name: "component-gallery"},
		{path: "/this-route-does-not-exist", name: "error-404"},
	}
	viewports := []layoutViewport{
		{width: 320, height: 640},
		{width: 375, height: 812},
		{width: 640, height: 900},
		{width: 768, height: 1024},
		{width: 1024, height: 768},
		{width: 1200, height: 900},
		{width: 1280, height: 800},
		{width: 1440, height: 900},
		{width: 1920, height: 1080},
	}
	themes := []string{"dark", "light"}
	var failures []string
	for _, theme := range themes {
		if err := runCDP(ctx, network.SetCookie("theme", theme).WithURL(base).Do); err != nil {
			t.Fatal(err)
		}
		for _, direction := range []string{"ltr", "rtl"} {
			for _, viewport := range viewports {
				width, height := viewport.width, viewport.height
				routes := matrixPages
				if width == viewports[0].width || width == viewports[1].width {
					routes = pages
				}
				if err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), int64(height))); err != nil {
					t.Fatalf("set viewport %dx%d: %v", width, height, err)
				}
				for _, route := range routes {
					path := route.path
					separator := "?"
					if strings.Contains(path, "?") {
						separator = "&"
					}
					lang := "en"
					if direction == "rtl" {
						lang = "ar"
					}
					if err := chromedp.Run(ctx, chromedp.Navigate(base+path+separator+"lang="+lang), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
						failures = append(failures, fmt.Sprintf("%s %s %s %d navigation: %v", route.name, theme, direction, width, err))
						continue
					}
					if route.name == "contact" && theme == "dark" && direction == "ltr" && width == viewports[0].width {
						var violations struct {
							Violations []struct {
								Nodes []struct {
									Target []string `json:"target"`
								} `json:"nodes"`
							} `json:"violations"`
						}
						if err := chromedp.Run(ctx, chromedp.Evaluate(`axe.run(document, {runOnly: ['aria-hidden-focus']})`, &violations, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
							return params.WithAwaitPromise(true)
						})); err != nil {
							failures = append(failures, fmt.Sprintf("%s honeypot axe scan: %v", route.name, err))
						} else if len(violations.Violations) > 0 {
							failures = append(failures, fmt.Sprintf("%s aria-hidden-focus violations: %+v", route.name, violations.Violations))
						}
					}
					var audit layoutAudit
					if err := chromedp.Run(ctx, chromedp.Evaluate(browserLayoutAudit, &audit)); err != nil {
						failures = append(failures, fmt.Sprintf("%s %s %s %d layout evaluation: %v", route.name, theme, direction, width, err))
						continue
					}
					for _, problem := range audit.Problems {
						if len(failures) < 200 {
							failures = append(failures, fmt.Sprintf("%s %s %s %d: %s", route.name, theme, direction, width, problem))
						}
					}
					if audit.Scroll > audit.Width {
						failures = append(failures, fmt.Sprintf("%s %s %s %d: page scroll width %d", route.name, theme, direction, width, audit.Scroll))
					}
					if audit.CLS >= 0.1 {
						failures = append(failures, fmt.Sprintf("%s %s %s %d: CLS %.3f", route.name, theme, direction, width, audit.CLS))
					}
					var contrast struct {
						Violations []struct {
							ID    string `json:"id"`
							Help  string `json:"help"`
							Nodes []struct {
								Target  []string `json:"target"`
								Summary string   `json:"failureSummary"`
							} `json:"nodes"`
						} `json:"violations"`
					}
					if width == viewports[0].width && direction == "ltr" {
						axe := `axe.run(document, {runOnly: ['color-contrast']})`
						if err := chromedp.Run(ctx, chromedp.Evaluate(axe, &contrast, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
							return params.WithAwaitPromise(true)
						})); err != nil {
							failures = append(failures, fmt.Sprintf("%s %s %s %d axe: %v", route.name, theme, direction, width, err))
						} else {
							for _, violation := range contrast.Violations {
								if len(failures) < 200 {
									for _, node := range violation.Nodes {
										failures = append(failures, fmt.Sprintf("%s %s %s %d contrast %s %v: %s", route.name, theme, direction, width, violation.ID, node.Target, node.Summary))
									}
								}
							}
						}
					}
					if route.name == "component-gallery" && width == viewports[0].width {
						if theme == "dark" && direction == "ltr" {
							for _, stateFailure := range exerciseGalleryPseudoStates(ctx) {
								if len(failures) < 200 {
									failures = append(failures, fmt.Sprintf("component gallery %s %s %d: %s", theme, direction, width, stateFailure))
								}
							}
						}
						var matrixStateProblems []string
						stateMatrix := `(() => {
  const problems=[];
  for (const gallery of document.querySelectorAll('.gallery-preview')) {
    for (const size of ['sm','lg','xl']) {
      const button=gallery.querySelector('[data-button-size="'+size+'"]');
      if (!button || !button.querySelector('.gallery-hover') || !button.querySelector('.gallery-active') || !button.querySelector('.gallery-focus') || !button.querySelector('.gallery-disabled:disabled') || !button.querySelector('.gallery-loading[aria-busy="true"] .spinner') || !button.querySelector('[aria-pressed="true"]')) problems.push('button '+size+' lacks one or more states');
    }
    for (const size of ['sm','lg']) {
      const input=gallery.querySelector('[data-input-size="'+size+'"]');
      if (!input || input.querySelectorAll('input').length!==5 || !input.querySelector('[aria-invalid="true"]') || !input.querySelector(':disabled') || !input.querySelector(':read-only')) problems.push('input '+size+' lacks one or more states');
      const toggle=gallery.querySelector('[data-toggle-size="'+size+'"]');
      if (!toggle || toggle.querySelectorAll('[role="switch"]').length!==5 || !toggle.querySelector('[role="switch"]:checked') || toggle.querySelectorAll('[role="switch"]:disabled').length!==2 || !toggle.querySelector('.gallery-focus')) problems.push('toggle '+size+' lacks off/on/focus/disabled states');
      const select=gallery.querySelector('[data-select-size="'+size+'"]');
      if (!select || !select.querySelector('select.gallery-hover.gallery-focus') || !select.querySelector('select[aria-invalid="true"][aria-describedby]') || !select.querySelector('select:disabled')) problems.push('select '+size+' lacks default/hover/focus/invalid/disabled states');
      const textarea=gallery.querySelector('[data-textarea-size="'+size+'"]');
      if (!textarea || !textarea.querySelector('textarea.gallery-hover.gallery-focus') || !textarea.querySelector('textarea[aria-invalid="true"][aria-describedby]') || !textarea.querySelector('textarea:disabled') || !textarea.querySelector('textarea:read-only')) problems.push('textarea '+size+' lacks default/hover/focus/invalid/disabled/read-only states');
      for (const [kind, selector] of [['select','select'],['textarea','textarea']]) {
        const control=gallery.querySelector('[data-'+kind+'-size="'+size+'"] '+selector+'.gallery-hover');
        const disabled=gallery.querySelector('[data-'+kind+'-size="'+size+'"] '+selector+':disabled');
        if (!control || !disabled || getComputedStyle(disabled).cursor!=='not-allowed') problems.push(kind+' '+size+' disabled state is not styled');
      }
    }
    for (const size of ['sm','lg','xl']) {
      const tile=gallery.querySelector('[data-tile-size="'+size+'"]');
      if (!tile || tile.querySelectorAll('.tile').length!==4 || !tile.querySelector('[aria-checked="true"]') || !tile.querySelector(':disabled') || !tile.querySelector('.gallery-hover') || !tile.querySelector('.gallery-focus')) problems.push('tile '+size+' lacks one or more states');
    }
    for (const size of ['sm','lg','xl']) {
      const group=gallery.querySelector('[data-button-size="'+size+'"]');
      const disabled=group?.querySelector('.gallery-disabled');
      const loading=group?.querySelector('.gallery-loading');
      if (!disabled || getComputedStyle(disabled).opacity==='1' || !loading || getComputedStyle(loading).opacity==='1') problems.push('button '+size+' disabled/loading state is not styled');
    }
    for (const size of ['sm','lg']) {
      const group=gallery.querySelector('[data-input-size="'+size+'"]');
      const normal=group?.querySelector('.gallery-focus');
      const invalid=group?.querySelector('[aria-invalid="true"]');
      const disabled=group?.querySelector(':disabled');
      const readonly=group?.querySelector('input:read-only');
      const normalStyle=normal&&getComputedStyle(normal);
      const disabledStyle=disabled&&getComputedStyle(disabled);
      const readonlyStyle=readonly&&getComputedStyle(readonly);
      if (!normal || !invalid || getComputedStyle(normal).borderColor===getComputedStyle(invalid).borderColor || !disabled || disabledStyle.cursor!=='not-allowed' || disabledStyle.backgroundColor===normalStyle.backgroundColor || !readonly || readonlyStyle.cursor!=='not-allowed' || readonlyStyle.backgroundColor===normalStyle.backgroundColor) problems.push('input '+size+' invalid/disabled/read-only state is not styled');
    }
    for (const size of ['sm','lg']) {
      const group=gallery.querySelector('[data-toggle-size="'+size+'"]');
      for (const toggle of group?.querySelectorAll('[role="switch"]:disabled') || []) if (getComputedStyle(toggle.nextElementSibling).opacity==='1') problems.push('toggle '+size+' disabled state is not styled');
    }
    for (const size of ['sm','lg','xl']) {
      const group=gallery.querySelector('[data-tile-size="'+size+'"]');
      const selected=group?.querySelector('[aria-checked="true"]');
      const disabled=group?.querySelector(':disabled');
      if (!selected || !disabled || getComputedStyle(disabled).opacity==='1') problems.push('tile '+size+' selected/disabled state is not styled');
    }
    const links=gallery.querySelectorAll('.gallery-links .nav-link');
    const current=gallery.querySelector('.gallery-links .nav-link[aria-current="page"]');
    if (links.length<2 || !current || !current.textContent.trim()) problems.push('link default/current-page fixtures are missing');
    if (current && getComputedStyle(current).fontWeight===getComputedStyle(links[0]).fontWeight && getComputedStyle(current).textDecorationLine===getComputedStyle(links[0]).textDecorationLine) problems.push('current-page link has no distinguishable state');
    for (const state of ['ok','warning','error','info','neutral']) {
      const badge=gallery.querySelector('.badge-'+state);
      const status=gallery.querySelector('.status-'+state);
      if (!badge || !badge.textContent.trim() || !status || !status.textContent.trim() || !status.querySelector('[aria-hidden="true"]')) problems.push('badge/status '+state+' lacks text or its non-color status icon');
    }
    const neutralStatus=gallery.querySelector('.status-neutral');
    const infoStatus=gallery.querySelector('.status-info');
    if (neutralStatus && infoStatus && getComputedStyle(neutralStatus).backgroundColor===getComputedStyle(infoStatus).backgroundColor) problems.push('informational and neutral status states are not visually distinct');
    for (const state of ['info','success','warning','error']) {
      const alert=gallery.querySelector('.alert-'+state);
      const toast=gallery.querySelector('.toast-'+state);
      if (!alert || !alert.textContent.trim() || !['status','alert'].includes(alert.getAttribute('role')) || !toast || !toast.textContent.trim() || !['status','alert'].includes(toast.getAttribute('role'))) problems.push('alert/toast '+state+' lacks content or a live-region role');
    }
    const alertColors=[...gallery.querySelectorAll('.alert-info,.alert-success,.alert-warning,.alert-error')].map(element=>getComputedStyle(element).backgroundColor);
    const toastColors=[...gallery.querySelectorAll('.toast-info,.toast-success,.toast-warning,.toast-error')].map(element=>getComputedStyle(element).borderInlineStartColor);
    if (new Set(alertColors).size!==4) problems.push('alert variants do not have distinct semantic colors');
    if (new Set(toastColors).size!==4) problems.push('toast variants do not have distinct semantic markers');
    const tables=gallery.querySelectorAll('.data-table');
    if (tables.length!==3 || tables[0]?.tBodies[0]?.rows.length!==0 || tables[1]?.tBodies[0]?.rows.length!==1 || tables[2]?.tBodies[0]?.rows.length!==25 || !tables[1]?.querySelector('[aria-sort="ascending"]')) problems.push('table empty/one/many/sorted states are incomplete');
    if (tables[2] && !tables[2].closest('.table-wrapper')) problems.push('many-row table is not inside its scroll wrapper');
    const suffix=gallery.dataset.galleryTheme+'-'+gallery.dataset.galleryDir;
    const modal=document.querySelector('#gallery-dialog-title-'+suffix)?.closest('dialog');
    const closing=document.querySelector('#gallery-closing-title-'+suffix)?.closest('dialog');
    if (!modal || !closing || !gallery.querySelector('[popover]')) problems.push('modal open/closing or popover fixture is missing');
    const hub=gallery.querySelector('.hub-link');
    if (!hub || !hub.querySelector('.hub-title') || !hub.querySelector('.hub-desc')) problems.push('hub entry default fixture is incomplete');
  }
  return problems;
})()`
						if err := chromedp.Run(ctx, chromedp.Evaluate(stateMatrix, &matrixStateProblems)); err != nil {
							failures = append(failures, fmt.Sprintf("component gallery %s %s %d state matrix evaluation: %v", theme, direction, width, err))
						} else {
							for _, problem := range matrixStateProblems {
								if len(failures) < 200 {
									failures = append(failures, fmt.Sprintf("component gallery %s %s %d: %s", theme, direction, width, problem))
								}
							}
						}
						var galleryResult struct {
							Count       int      `json:"count"`
							Bad         []string `json:"bad"`
							ListSizes   []int    `json:"listSizes"`
							LongLengths []int    `json:"longLengths"`
						}
						galleryJS := `(() => { const selectors = ['.btn-sm','.btn-lg','.btn-xl','.input-sm','.input-lg','.toggle-sm .toggle-track','.toggle-lg .toggle-track','.tile-sm','.tile-lg','.tile-xl','.badge-sm','.badge-lg','.empty-state-lg','.empty-state-xl']; const bad=[]; let count=0; for (const selector of selectors) for (const element of document.querySelectorAll(selector)) { count++; const rect=element.getBoundingClientRect(); const expected=selector.includes('.btn-sm') || selector.includes('.input-sm') || selector.includes('.toggle-sm') ? (innerWidth < 768 ? 44 : 32) : selector.includes('.btn-lg') || selector.includes('.input-lg') || selector.includes('.toggle-lg') ? 52 : selector.includes('.btn-xl') ? 60 : 0; if (!rect.width || !rect.height || expected && Math.round(rect.height) < expected) bad.push(selector + ' rendered ' + Math.round(rect.width) + 'x' + Math.round(rect.height) + ' expected height >= ' + expected); } const listSizes=[...document.querySelectorAll('.data-table tbody')].map(body=>body.rows.length); if (listSizes.length!==18 || listSizes.some((size,index)=>size!==[0,1,25][index%3])) bad.push('gallery list sizes were ' + listSizes.join('/')); const onion=document.querySelector('.footer-onion')?.textContent.trim() || ''; const token=document.querySelector('.copy-value')?.textContent.trim() || ''; const name=document.querySelector('.break-anywhere')?.textContent.trim() || ''; const longLengths=[onion.length,token.length,name.length]; if (longLengths[0]!==62 || longLengths[1]!==64 || longLengths[2]!==64) bad.push('stress value lengths were ' + longLengths.join('/')); return {count,bad,listSizes,longLengths}; })()`
						if err := chromedp.Run(ctx, chromedp.Evaluate(galleryJS, &galleryResult)); err != nil {
							failures = append(failures, fmt.Sprintf("component gallery %s %s %d size audit: %v", theme, direction, width, err))
						} else {
							for _, problem := range galleryResult.Bad {
								failures = append(failures, fmt.Sprintf("component gallery %s %s %d: %s", theme, direction, width, problem))
							}
						}
					}
					if route.name == "home" && width < 768 {
						var drawer struct {
							Width          float64 `json:"width"`
							Height         float64 `json:"height"`
							Links          int     `json:"links"`
							MatchesDesktop bool    `json:"matchesDesktop"`
							Open           bool    `json:"open"`
						}
						drawerJS := `(() => { const toggle=document.querySelector('#nav-toggle'); if (!toggle) return {open:false}; toggle.checked=true; const panel=document.querySelector('.nav-panel'); const rect=panel.getBoundingClientRect(); const desktop=[...document.querySelectorAll('.nav-links a')].map(a=>a.getAttribute('href')); const mobile=[...panel.querySelectorAll('a[href]')].map(a=>a.getAttribute('href')); return {open:toggle.checked,width:rect.width,height:rect.height,links:mobile.length,matchesDesktop:mobile.length===desktop.length && mobile.every((href,index)=>href===desktop[index])}; })()`
						if err := chromedp.Run(ctx, chromedp.Evaluate(drawerJS, &drawer)); err == nil && (!drawer.Open || drawer.Height+1 < float64(height) || drawer.Links == 0 || !drawer.MatchesDesktop) {
							failures = append(failures, fmt.Sprintf("mobile navigation drawer is incomplete at %s %s %dx%d: %+v", theme, direction, width, height, drawer))
						}
					}
				}
			}
		}
	}
	// Auto mode is exercised at a mobile and desktop width in both emulated OS themes.
	autoBackgrounds := make(map[int]map[string]string)
	for _, osTheme := range []string{"light", "dark"} {
		if err := runCDP(ctx, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: osTheme}}).Do); err != nil {
			t.Fatal(err)
		}
		if err := runCDP(ctx, network.SetCookie("theme", "auto").WithURL(base).Do); err != nil {
			t.Fatal(err)
		}
		for _, viewport := range []layoutViewport{{width: 320, height: 640}, {width: 768, height: 1024}, {width: 1920, height: 1080}} {
			width, height := viewport.width, viewport.height
			if err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), int64(height)), chromedp.Navigate(base+"/debug/components"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
				failures = append(failures, fmt.Sprintf("component gallery auto/%s/%dx%d navigation: %v", osTheme, width, height, err))
				continue
			}
			var rendered string
			if err := chromedp.Run(ctx, chromedp.Evaluate(`getComputedStyle(document.querySelector('[data-gallery-theme="auto"]')).getPropertyValue('--color-bg').trim()`, &rendered)); err != nil || rendered == "" {
				failures = append(failures, fmt.Sprintf("component gallery auto mode failed for OS %s at %d: %q (%v)", osTheme, width, rendered, err))
			} else {
				if autoBackgrounds[width] == nil {
					autoBackgrounds[width] = make(map[string]string)
				}
				autoBackgrounds[width][osTheme] = rendered
			}
		}
	}
	for width, backgrounds := range autoBackgrounds {
		if backgrounds["light"] == backgrounds["dark"] {
			failures = append(failures, fmt.Sprintf("component gallery auto theme did not follow OS color scheme at width %d", width))
		}
	}
	if err := runCDP(ctx, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}).Do); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(375, 812), chromedp.Navigate(base+"/debug/components?lang=en"), chromedp.WaitReady("body", chromedp.ByQuery)); err != nil {
		failures = append(failures, "reduced-motion gallery navigation: "+err.Error())
	} else {
		var reducedMotion struct {
			Animation  string `json:"animation"`
			Transition string `json:"transition"`
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => ({animation:getComputedStyle(document.querySelector('.spinner')).animationName,transition:getComputedStyle(document.querySelector('.btn')).transitionDuration}))()`, &reducedMotion)); err != nil || reducedMotion.Animation != "none" || reducedMotion.Transition != "0s" {
			failures = append(failures, fmt.Sprintf("reduced-motion preference was not honored: animation=%q transition=%q error=%v", reducedMotion.Animation, reducedMotion.Transition, err))
		}
	}
	if err := runCDP(ctx, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{}).Do); err != nil {
		failures = append(failures, "reset reduced-motion emulation: "+err.Error())
	}
	if err := runCDP(ctx, network.SetCookie("theme", "dark").WithURL(base).Do); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(320, 640)); err != nil {
		t.Fatal(err)
	}
	for _, route := range pages {
		path := route.path
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		if err := chromedp.Run(ctx, chromedp.Navigate(base+path+separator+"lang=ar"), chromedp.WaitReady("body", chromedp.ByQuery), chromedp.Evaluate(`document.documentElement.style.setProperty('font-size','200%','important')`, nil)); err != nil {
			failures = append(failures, fmt.Sprintf("%s RTL 200%% text zoom navigation: %v", route.name, err))
			continue
		}
		var audit layoutAudit
		if err := chromedp.Run(ctx, chromedp.Evaluate(browserLayoutAudit, &audit)); err != nil {
			failures = append(failures, fmt.Sprintf("%s RTL 200%% text zoom layout evaluation: %v", route.name, err))
			continue
		}
		for _, problem := range audit.Problems {
			if len(failures) < 200 {
				failures = append(failures, fmt.Sprintf("%s RTL 200%% text zoom: %s", route.name, problem))
			}
		}
		if audit.Scroll > audit.Width {
			failures = append(failures, fmt.Sprintf("%s RTL 200%% text zoom: page scroll width %d exceeds %d", route.name, audit.Scroll, audit.Width))
		}
	}
	eventMu.Lock()
	defer eventMu.Unlock()
	if len(browserMessages) > 0 {
		failures = append(failures, "browser console errors/warnings: "+strings.Join(browserMessages, " | "))
	}
	if len(failures) > 0 {
		if len(failures) > 200 {
			failures = append(failures[:200], fmt.Sprintf("... and %d additional browser layout failures", len(failures)-200))
		}
		for _, failure := range failures {
			t.Error(failure)
		}
	}
}

func TestComponentGalleryMobileSizingAndHoverStyles(t *testing.T) {
	ctx, cancel := newBrowserWithTimeout(t, false, 2*time.Minute)
	defer cancel()
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.SetExtraHTTPHeaders(network.Headers{"Accept": "text/html", "Authorization": "Bearer " + operatorToken(t)}),
		emulation.SetDeviceMetricsOverride(320, 800, 1, false),
		chromedp.Navigate(strings.TrimRight(baseURL(t), "/")+"/debug/components"),
		chromedp.WaitVisible(".gallery-preview[data-gallery-theme=dark]", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	var inputHeight float64
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => parseFloat(getComputedStyle(document.querySelector('.gallery-preview[data-gallery-theme="dark"] input.input-lg')).minHeight))()`, &inputHeight)); err != nil {
		t.Fatal(err)
	}
	if inputHeight < 52 {
		t.Errorf("mobile .input-lg min-height = %.0fpx, want at least 52px", inputHeight)
	}
	for _, selector := range []string{
		`.gallery-preview[data-gallery-theme="dark"] .tile-sm.gallery-hover`,
		`.gallery-preview[data-gallery-theme="dark"] input.input-sm.gallery-hover`,
	} {
		var before string
		if err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`getComputedStyle(document.querySelector(%q)).backgroundColor`, selector), &before)); err != nil {
			t.Fatal(err)
		}
		if err := forceGalleryPseudoState(ctx, selector, []string{"hover"}); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(ctx, chromedp.Sleep(200*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		var hover struct {
			Matches bool   `json:"matches"`
			After   string `json:"after"`
		}
		expression := fmt.Sprintf(`(() => { const e=document.querySelector(%q); return {matches:e.matches(':hover'),after:getComputedStyle(e).backgroundColor}; })()`, selector)
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &hover)); err != nil {
			t.Fatal(err)
		}
		if err := forceGalleryPseudoState(ctx, selector, nil); err != nil {
			t.Fatal(err)
		}
		if !hover.Matches || before == hover.After {
			t.Errorf("%s hover background = %q (default %q), hover active=%t", selector, hover.After, before, hover.Matches)
		}
	}
	var inputStates struct {
		Normal         string `json:"normal"`
		NormalBorder   string `json:"normalBorder"`
		InvalidBorder  string `json:"invalidBorder"`
		Disabled       string `json:"disabled"`
		DisabledCursor string `json:"disabledCursor"`
		ReadOnly       string `json:"readOnly"`
		ReadOnlyCursor string `json:"readOnlyCursor"`
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const g=document.querySelector('.gallery-preview[data-gallery-theme="dark"] [data-input-size="sm"]'); const normal=g.querySelector('.gallery-focus'); const invalid=g.querySelector('[aria-invalid="true"]'); return {normal:getComputedStyle(normal).backgroundColor,normalBorder:getComputedStyle(normal).borderColor,invalidBorder:getComputedStyle(invalid).borderColor,disabled:getComputedStyle(g.querySelector(':disabled')).backgroundColor,disabledCursor:getComputedStyle(g.querySelector(':disabled')).cursor,readOnly:getComputedStyle(g.querySelector('input:read-only')).backgroundColor,readOnlyCursor:getComputedStyle(g.querySelector('input:read-only')).cursor}; })()`, &inputStates)); err != nil {
		t.Fatal(err)
	}
	if inputStates.NormalBorder == inputStates.InvalidBorder || inputStates.DisabledCursor != "not-allowed" || inputStates.Disabled == inputStates.Normal || inputStates.ReadOnlyCursor != "not-allowed" || inputStates.ReadOnly == inputStates.Normal {
		t.Errorf("disabled/read-only input styles are incomplete: %+v", inputStates)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(strings.TrimRight(baseURL(t), "/")+"/debug/components"), chromedp.WaitVisible(`dialog.modal[aria-labelledby="gallery-dialog-title-dark-ltr"]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const closing=document.querySelector('#gallery-closing-title-dark-ltr').closest('dialog'); if (closing.open) closing.close(); const dialog=document.querySelector('#gallery-dialog-title-dark-ltr').closest('dialog'); dialog.removeAttribute('open'); dialog.showModal(); const buttons=dialog.querySelectorAll('button'); buttons[buttons.length-1].focus(); })()`, nil)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		if err := input.DispatchKeyEvent(input.KeyDown).WithKey("Tab").WithCode("Tab").Do(ctx); err != nil {
			return err
		}
		return input.DispatchKeyEvent(input.KeyUp).WithKey("Tab").WithCode("Tab").Do(ctx)
	})); err != nil {
		t.Fatal(err)
	}
	var focusStayedInDialog bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('#gallery-dialog-title-dark-ltr').closest('dialog').contains(document.activeElement)`, &focusStayedInDialog)); err != nil {
		t.Fatal(err)
	}
	if !focusStayedInDialog {
		t.Error("Tab moved focus outside the modal dialog")
	}
}

func TestRTLTextZoomDoesNotOverflowHeader(t *testing.T) {
	ctx, cancel := newBrowserWithTimeout(t, false, 2*time.Minute)
	defer cancel()
	base := strings.TrimRight(baseURL(t), "/")
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.SetExtraHTTPHeaders(network.Headers{"Accept": "text/html", "Authorization": "Bearer " + operatorToken(t)}),
		emulation.SetDeviceMetricsOverride(320, 640, 1, false),
	); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{`/?lang=ar`, `/server?lang=ar`, `/healthz?lang=ar`, `/search?q=90210&lang=ar`, `/server/about?lang=ar`, `/server/healthz?lang=ar`, `/server/contact?type=dmca&lang=ar`, `/debug/components?lang=ar`} {
		if err := chromedp.Run(ctx, chromedp.Navigate(base+path), chromedp.WaitReady("body", chromedp.ByQuery), chromedp.Evaluate(`document.documentElement.style.setProperty('font-size','200%','important')`, nil)); err != nil {
			t.Fatalf("navigate %s: %v", path, err)
		}
		var audit layoutAudit
		if err := chromedp.Run(ctx, chromedp.Evaluate(browserLayoutAudit, &audit)); err != nil {
			t.Fatalf("audit %s: %v", path, err)
		}
		if audit.Scroll > 320 {
			t.Errorf("%s at RTL 200%% zoom scroll width = %d, want <=320", path, audit.Scroll)
			var overflowElements []map[string]any
			if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => [...document.querySelectorAll('body *')].filter((element) => element.scrollWidth > element.clientWidth + 1).map((element) => { const rect=element.getBoundingClientRect(); return {tag:element.tagName.toLowerCase(),className:typeof element.className==='string'?element.className:'',id:element.id,scrollWidth:element.scrollWidth,clientWidth:element.clientWidth,left:rect.left,right:rect.right,overflowX:getComputedStyle(element).overflowX}; }).slice(0,30))()`, &overflowElements)); err != nil {
				t.Fatal(err)
			}
			t.Logf("overflowing descendants on %s: %+v", path, overflowElements)
			var toastBounds []map[string]any
			if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => [...document.querySelectorAll('.gallery-preview .toast')].map((element) => { const rect=element.getBoundingClientRect(); const style=getComputedStyle(element); return {className:element.className,dir:element.closest('.gallery-preview').dir,left:rect.left,right:rect.right,width:rect.width,scrollWidth:element.scrollWidth,clientWidth:element.clientWidth,transform:style.transform,display:style.display,position:style.position}; }))()`, &toastBounds)); err != nil {
				t.Fatal(err)
			}
			t.Logf("component gallery toast bounds on %s: %+v", path, toastBounds)
		}
		for _, problem := range audit.Problems {
			if strings.Contains(problem, "horizontal overflow") || strings.Contains(problem, "outside viewport") {
				t.Errorf("%s at RTL 200%% zoom: %s", path, problem)
			}
		}
	}
}

func exerciseGalleryPseudoStates(ctx context.Context) []string {
	const discoverTargets = `(() => {
  const definitions = [
    ['button', '.btn-sm.gallery-hover'], ['button', '.btn-sm.gallery-active'], ['button', '.btn-sm.gallery-focus'],
    ['button', '.btn-lg.gallery-hover'], ['button', '.btn-lg.gallery-active'], ['button', '.btn-lg.gallery-focus'],
    ['button', '.btn-xl.gallery-hover'], ['button', '.btn-xl.gallery-active'], ['button', '.btn-xl.gallery-focus'],
    ['link', '.nav-link'], ['hub', '.hub-link'],
    ['input', 'input.input-sm.gallery-hover'], ['input', 'input.input-sm.gallery-focus'],
    ['input', 'input.input-lg.gallery-hover'], ['input', 'input.input-lg.gallery-focus'],
    ['toggle', '.toggle-sm input.gallery-focus'], ['toggle', '.toggle-lg input.gallery-focus'], ['check', '.check-box.gallery-focus'],
    ['radio', 'input[type=radio].gallery-focus'],
    ['tile', '.tile-sm.gallery-hover'], ['tile', '.tile-sm.gallery-focus'],
    ['tile', '.tile-lg.gallery-hover'], ['tile', '.tile-lg.gallery-focus'],
    ['tile', '.tile-xl.gallery-hover'], ['tile', '.tile-xl.gallery-focus']
  ];
  for (const size of ['sm','lg']) {
    definitions.push(['select', 'select.input-'+size+'.gallery-hover']);
    definitions.push(['select', 'select.input-'+size+'.gallery-focus']);
    definitions.push(['textarea', 'textarea.input-'+size+'.gallery-hover']);
    definitions.push(['textarea', 'textarea.input-'+size+'.gallery-focus']);
  }
  const targets = [];
  let id = 0;
  for (const gallery of document.querySelectorAll('.gallery-preview')) {
    for (const [kind, selector] of definitions) {
      const element = gallery.querySelector(selector);
      if (!element) continue;
      if (element.hasAttribute('data-gallery-test-target')) continue;
      const hit = element.matches('.toggle input') ? element.closest('label') : element;
      const rect = hit.getBoundingClientRect();
      if (!rect.width || !rect.height) continue;
      element.setAttribute('data-gallery-test-target', String(id));
      targets.push({id,kind});
      id++;
    }
  }
  return targets;
})()`
	var targets []galleryInteractionTarget
	if err := chromedp.Run(ctx, chromedp.Evaluate(discoverTargets, &targets)); err != nil {
		return []string{"discover pseudo-state controls: " + err.Error()}
	}
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error { return css.Enable().Do(ctx) })); err != nil {
		return []string{"enable CSS pseudo-state inspection: " + err.Error()}
	}
	failures := make([]string, 0)
	for _, target := range targets {
		selector := fmt.Sprintf(`[data-gallery-test-target="%d"]`, target.ID)
		hitSelector := fmt.Sprintf(`[data-gallery-test-hit="%d"]`, target.ID)
		var point struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		}
		scrollExpression := fmt.Sprintf(`(() => { const e=document.querySelector(%q); const target=e.matches('.toggle input') ? e.closest('label') : e; target.setAttribute('data-gallery-test-hit',%q); target.scrollIntoView({block:'center',inline:'center'}); const r=target.getBoundingClientRect(); return {x:r.left+r.width/2,y:r.top+r.height/2}; })()`, selector, fmt.Sprint(target.ID))
		if err := chromedp.Run(ctx, chromedp.Evaluate(scrollExpression, &point)); err != nil {
			failures = append(failures, fmt.Sprintf("%s scroll into view: %v", target.Kind, err))
			continue
		}
		if err := forceGalleryPseudoState(ctx, selector, nil); err != nil {
			failures = append(failures, fmt.Sprintf("%s clear pseudo-state before hover check: %v", target.Kind, err))
			continue
		}
		if err := forceGalleryPseudoState(ctx, hitSelector, []string{"hover"}); err != nil {
			failures = append(failures, fmt.Sprintf("%s hover action: %v", target.Kind, err))
			continue
		}
		if target.Kind == "tile" {
			if err := chromedp.Run(ctx, chromedp.Sleep(200*time.Millisecond)); err != nil {
				failures = append(failures, fmt.Sprintf("%s hover transition: %v", target.Kind, err))
				continue
			}
		}
		var hover struct {
			Matches bool `json:"matches"`
		}
		expression := fmt.Sprintf(`(() => { const e=document.querySelector(%q); const target=e.matches('.toggle input') ? e.closest('label') : e; return {matches:target.matches(':hover')}; })()`, selector)
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &hover)); err != nil || !hover.Matches {
			failures = append(failures, fmt.Sprintf("%s hover pseudo-state was not active: %v", target.Kind, err))
		}
		if err := forceGalleryPseudoState(ctx, hitSelector, nil); err != nil {
			failures = append(failures, fmt.Sprintf("%s hover cleanup: %v", target.Kind, err))
		}
		focusSelector := selector
		if err := forceGalleryPseudoState(ctx, focusSelector, []string{"focus-visible"}); err != nil {
			failures = append(failures, fmt.Sprintf("%s focus-visible action: %v", target.Kind, err))
			continue
		}
		focusExpression := fmt.Sprintf(`(() => { const e=document.querySelector(%q); const target=e.closest('.toggle')?.querySelector('.toggle-track') || e; return {focused:e.matches(':focus-visible'),ring:getComputedStyle(target).boxShadow}; })()`, selector)
		var focus struct {
			Focused bool   `json:"focused"`
			Ring    string `json:"ring"`
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(focusExpression, &focus)); err != nil || !focus.Focused || focus.Ring == "none" {
			failures = append(failures, fmt.Sprintf("%s focus-visible state has no visible ring: %v (%s)", target.Kind, err, focus.Ring))
		}
		if err := forceGalleryPseudoState(ctx, focusSelector, nil); err != nil {
			failures = append(failures, fmt.Sprintf("%s focus-visible cleanup: %v", target.Kind, err))
		}
		if target.Kind == "button" {
			if err := forceGalleryPseudoState(ctx, hitSelector, []string{"active"}); err != nil {
				failures = append(failures, "button active action: "+err.Error())
				continue
			}
			var active struct {
				Matches bool   `json:"matches"`
				Shadow  string `json:"shadow"`
			}
			activeExpression := fmt.Sprintf(`(() => { const e=document.querySelector(%q); return {matches:e.matches(':active'),shadow:getComputedStyle(e).boxShadow}; })()`, selector)
			activeErr := chromedp.Run(ctx, chromedp.Evaluate(activeExpression, &active))
			if err := forceGalleryPseudoState(ctx, hitSelector, nil); err != nil {
				failures = append(failures, "button active cleanup: "+err.Error())
			}
			if activeErr != nil || !active.Matches || active.Shadow == "none" {
				failures = append(failures, fmt.Sprintf("button active pseudo-state has no pressed style: %v (%s)", activeErr, active.Shadow))
			}
		}
	}
	modalState := `(() => {
  const gallery=document.querySelector('.gallery-preview');
  const dialog=document.querySelector('#gallery-dialog-title-dark-ltr').closest('dialog');
  const popover=gallery.querySelector('[popover]');
  dialog.removeAttribute('open'); dialog.showModal();
  const buttons=dialog.querySelectorAll('button');
  buttons[buttons.length-1].focus();
  const result={modalOpen:dialog.open,modal:dialog.matches(':modal'),backdrop:getComputedStyle(dialog,'::backdrop').backgroundColor,popover:false};
  if (popover.matches(':popover-open')) popover.hidePopover();
  popover.showPopover(); result.popover=popover.matches(':popover-open');
  return result;
})()`
	var modal struct {
		Open     bool   `json:"modalOpen"`
		Modal    bool   `json:"modal"`
		Backdrop string `json:"backdrop"`
		Popover  bool   `json:"popover"`
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(modalState, &modal)); err != nil {
		failures = append(failures, "open modal/popover state: "+err.Error())
	} else {
		if !modal.Open || !modal.Modal || modal.Backdrop == "rgba(0, 0, 0, 0)" || !modal.Popover {
			failures = append(failures, fmt.Sprintf("modal/popover open state incomplete: %+v", modal))
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const p=document.querySelector('.gallery-preview [popover]'); if (p.matches(':popover-open')) p.hidePopover(); })()`, nil)); err != nil {
			failures = append(failures, "close popover before modal focus-loop check: "+err.Error())
		}
		if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			if err := input.DispatchKeyEvent(input.KeyDown).WithKey("Tab").WithCode("Tab").Do(ctx); err != nil {
				return err
			}
			return input.DispatchKeyEvent(input.KeyUp).WithKey("Tab").WithCode("Tab").Do(ctx)
		})); err != nil {
			failures = append(failures, "modal focus-loop Tab action: "+err.Error())
		} else {
			var focusLoop bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const d=document.querySelector('#gallery-dialog-title-dark-ltr').closest('dialog'); return d.contains(document.activeElement); })()`, &focusLoop)); err != nil || !focusLoop {
				failures = append(failures, fmt.Sprintf("modal focus escaped during Tab navigation: %v", err))
			}
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const d=document.querySelector('#gallery-dialog-title-dark-ltr').closest('dialog'); if (d.open) d.close(); const p=document.querySelector('.gallery-preview [popover]'); if (p.matches(':popover-open')) p.hidePopover(); })()`, nil)); err != nil {
			failures = append(failures, "close gallery modal/popover: "+err.Error())
		}
	}
	return failures
}

func forceGalleryPseudoState(ctx context.Context, selector string, states []string) error {
	return chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		root, err := dom.GetDocument().Do(ctx)
		if err != nil {
			return err
		}
		nodeID, err := dom.QuerySelector(root.NodeID, selector).Do(ctx)
		if err != nil {
			return err
		}
		if nodeID == 0 {
			return fmt.Errorf("pseudo-state target %s was not found", selector)
		}
		return css.ForcePseudoState(nodeID, states).Do(ctx)
	}))
}
