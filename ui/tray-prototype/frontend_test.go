package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// TestFrontendScriptParses — скрипт страницы разбирается. Урок 0.4.7:
// настоящий перевод строки внутри JS-строки ломал весь <script
// type="module"> — окно мёртвое (ни планеты, ни кнопок), а Go-сборка и
// тесты зелёные. Нет node — пропуск (сборка .app проверяет сама).
func TestFrontendScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node не найден")
	}
	html, err := os.ReadFile(filepath.Join("frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindAllSubmatch(html, -1)
	if len(blocks) == 0 {
		t.Fatal("в index.html нет <script type=\"module\">")
	}
	for i, b := range blocks {
		f := filepath.Join(t.TempDir(), "page.mjs")
		if err := os.WriteFile(f, b[1], 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", f).CombinedOutput(); err != nil {
			t.Fatalf("скрипт %d страницы не разбирается:\n%s", i, out)
		}
	}
}

// A missing literal DOM lookup aborts initialization although the JS parses.
func TestFrontendLiteralElementIDsExist(t *testing.T) {
	html, err := os.ReadFile(filepath.Join("frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bid=["']([^"']+)["']`).FindAllSubmatch(html, -1) {
		ids[string(m[1])] = true
	}
	blocks := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindAllSubmatch(html, -1)
	if len(blocks) == 0 {
		t.Fatal("отсутствует скрипт интерфейса")
	}
	for _, block := range blocks {
		for _, m := range regexp.MustCompile(`\$\(['"]([^'"]+)['"]\)`).FindAllSubmatch(block[1], -1) {
			if id := string(m[1]); !ids[id] {
				t.Errorf("скрипт обращается к отсутствующему элементу %q", id)
			}
		}
	}
}

func TestFrontendWinterFrostedGlass(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node не найден")
	}
	html, err := os.ReadFile(filepath.Join("frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindSubmatch(html)
	if block == nil {
		t.Fatal("module script not found")
	}
	ids := regexp.MustCompile(`\bid="([^"]+)"`).FindAllSubmatch(html, -1)
	var idList string
	for _, m := range ids {
		idList += "elements[" + strconv.Quote(string(m[1])) + "]=element('div');\n"
	}
	frostMatches := regexp.MustCompile(`data-frost="([^"]+)"`).FindAllSubmatch(html, -1)
	if len(frostMatches) < 6 {
		t.Fatalf("expected at least 6 data-frost panels in index.html, got %d", len(frostMatches))
	}
	var frostSetup string
	for _, m := range frostMatches {
		frostSetup += "frostEls.push(makeFrostHost(" + strconv.Quote(string(m[1])) + "));\n"
	}
	setup := `
const events = {}, elements = {}, frostEls = [];
const navigator = {};
function makeClassList(el) {
  const classes = new Set();
  const sync = () => { el._className = [...classes].join(' '); };
  return {
    toggle(c, force){ if (force === undefined) { if (classes.has(c)) classes.delete(c); else classes.add(c); } else if (force) classes.add(c); else classes.delete(c); sync(); },
    add(c){ for (const p of String(c).split(/\s+/).filter(Boolean)) classes.add(p); sync(); },
    remove(c){ classes.delete(c); sync(); },
    contains(c){ return classes.has(c); }
  };
}
function element(tag) {
  const el = {
    tagName: tag || 'div', attrs: {}, children: [], style: {}, dataset: {}, handlers: {},
    value: '', textContent: '', innerHTML: '', _className: '',
    get firstChild(){ return this.children[0] || null; },
    get className(){ return this._className; },
    set className(v){ this._className = String(v); this.classList = makeClassList(this); this.classList.add(v); },
    addEventListener(n,f){ this.handlers[n] = f; },
    setAttribute(k,v){ this.attrs[k] = String(v); if (k === 'class') this.className = v; },
    appendChild(c){ c.parentNode = this; this.children.push(c); return c; },
    insertBefore(c, ref){ c.parentNode = this; const i = ref ? this.children.indexOf(ref) : -1; if (i >= 0) this.children.splice(i, 0, c); else this.children.unshift(c); return c; },
    remove(){ if (this.parentNode) { const i = this.parentNode.children.indexOf(this); if (i >= 0) this.parentNode.children.splice(i, 1); } },
    querySelector(){ return element('div'); }, focus(){}, closest(){ return null; }
  };
  el.classList = makeClassList(el);
  return el;
}
function makeFrostHost(kind) { const el = element('div'); el.dataset.frost = kind; return el; }
` + idList + frostSetup + `
const body = element('body');
const document = {
  body,
  getElementById(id){ return elements[id] || null; },
  querySelectorAll(sel){ return sel === '[data-frost]' ? frostEls : []; },
  createElement(tag){ return element(tag); },
  createElementNS(_ns, tag){ return element(tag); },
  activeElement: null
};
const wails = { Events: { On(n,f){ events[n] = f; }, Emit(){} } };
class MeridianPlanet {
  constructor(_c, _s, cb){ this.cb = cb; this.enabled = true; this.cb(false, 'spring'); }
  setState(){} setEnabled(){} setRelay(){}
  setSeason(s){ this.cb(s === 'winter', s); }
}
function walk(node, fn) { fn(node); for (const c of node.children || []) walk(c, fn); }
`
	script := regexp.MustCompile(`(?m)^\s*import \* as wails from [^;]+;`).ReplaceAll(block[1], nil)
	assertions := `
// Вне зимнего сезона: без w-zima и без SVG-слоёв изморози.
if (body.classList.contains('w-zima')) throw Error('w-zima must be off in spring');
for (const h of frostEls) if (h.children.length !== 0) throw Error('frost nodes must not exist in spring');

// Зимний сезон: w-zima, нерастягиваемый 220x220 pattern, 4 угловых 78x78 SVG и w-cap на главных карточках.
events.state({data:{state:'disconnected', season:'winter'}});
if (!body.classList.contains('w-zima') || body.dataset.season !== 'winter') throw Error('w-zima not enabled in winter');
for (const h of frostEls) {
  const frost = h.children.find((c) => c.classList.contains('w-frost'));
  if (!frost) throw Error('missing .w-frost on ' + h.dataset.frost);
  let hasPattern = false, hasTurb = false, corners = 0;
  walk(frost, (n) => {
    if (n.tagName === 'pattern' && n.attrs.width === '220' && n.attrs.height === '220' && n.attrs.patternUnits === 'userSpaceOnUse') hasPattern = true;
    if (n.tagName === 'feTurbulence' && n.attrs.type === 'fractalNoise') hasTurb = true;
    if (n.tagName === 'svg' && n.attrs.viewBox === '0 0 78 78' && n.classList.contains('w-corner')) corners++;
  });
  if (!hasPattern || !hasTurb || corners !== 4) throw Error('invalid frost SVG structure: pattern=' + hasPattern + ' turb=' + hasTurb + ' corners=' + corners);
  const cap = h.children.find((c) => c.classList.contains('w-cap'));
  if (h.dataset.frost === 'compact-nocap' && cap) throw Error('unexpected .w-cap on compact-nocap');
  if (h.dataset.frost !== 'compact-nocap' && !cap) throw Error('missing .w-cap on ' + h.dataset.frost);
}

// Идемпотентность: повторный рендер зимой не дублирует слои.
events.state({data:{state:'connected', season:'winter'}});
for (const h of frostEls) {
  const frosts = h.children.filter((c) => c.classList.contains('w-frost'));
  if (frosts.length !== 1) throw Error('duplicate .w-frost nodes: ' + frosts.length);
}

// Наступление весны (1 марта): автоматическое выключение и очистка слоёв.
events.state({data:{state:'disconnected', season:'spring'}});
if (body.classList.contains('w-zima') || body.dataset.season !== 'spring') throw Error('w-zima did not turn off in spring');
for (const h of frostEls) if (h.children.length !== 0) throw Error('frost nodes leaked after winter ended');
`
	f := filepath.Join(t.TempDir(), "frontend-winter-frost.cjs")
	if err := os.WriteFile(f, []byte(setup+string(script)+assertions), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("winter frosted glass test failed: %s", out)
	}
}
