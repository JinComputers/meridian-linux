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
// тесты зелёные. Нет node — пропуск (сборка проверяет сама).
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

func TestFrontendSeasonalGlass(t *testing.T) {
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
const events = {}, emitted = [], elements = {}, frostEls = [];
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
const wails = { Events: { On(n,f){ events[n] = f; }, Emit(n,d){ emitted.push([n, d]); } } };
class MeridianPlanet {
  constructor(_c, _s, cb){ this.cb = cb; this.enabled = true; this.cb(false, 'spring'); }
  setState(){} setEnabled(){} setRelay(){}
  setSeason(s){ const resolved = s === 'auto' ? 'spring' : s; this.cb(resolved === 'winter', resolved); }
}
function walk(node, fn) { fn(node); for (const c of node.children || []) walk(c, fn); }
`
	script := regexp.MustCompile(`(?m)^\s*import \* as wails from [^;]+;`).ReplaceAll(block[1], nil)
	assertions := `
const expectedMatrix = {
  spring: '0 0 0 0 0.56  0 0 0 0 0.96  0 0 0 0 0.78  0 0 0 0.34 -0.10',
  summer: '0 0 0 0 1.00  0 0 0 0 0.84  0 0 0 0 0.44  0 0 0 0.32 -0.10',
  autumn: '0 0 0 0 0.96  0 0 0 0 0.62  0 0 0 0 0.34  0 0 0 0.34 -0.10',
  winter: '0 0 0 0 0.86  0 0 0 0 0.94  0 0 0 0 1  0 0 0 0.48 -0.14',
};
function assertSeason(season) {
  if (!body.classList.contains('w-season') || body.dataset.season !== season) {
    throw Error('w-season/dataset mismatch for ' + season);
  }
  if (body.classList.contains('w-zima') !== (season === 'winter')) {
    throw Error('w-zima flag wrong for ' + season);
  }
  for (const h of frostEls) {
    const frosts = h.children.filter((c) => c.classList.contains('w-frost'));
    if (frosts.length !== 1) throw Error(season + ' expected 1 .w-frost, got ' + frosts.length);
    let hasPattern = false, hasTurb = false, matrixVal = '', corners = 0;
    walk(frosts[0], (n) => {
      if (n.tagName === 'pattern' && n.attrs.width === '220' && n.attrs.height === '220' && n.attrs.patternUnits === 'userSpaceOnUse') hasPattern = true;
      if (n.tagName === 'feTurbulence' && n.attrs.type === 'fractalNoise') hasTurb = true;
      if (n.tagName === 'feColorMatrix') matrixVal = n.attrs.values;
      if (n.tagName === 'svg' && n.attrs.viewBox === '0 0 78 78' && n.classList.contains('w-corner')) corners++;
    });
    if (!hasPattern || !hasTurb || corners !== 4 || matrixVal !== expectedMatrix[season]) {
      throw Error(season + ' invalid frost SVG: pattern=' + hasPattern + ' turb=' + hasTurb + ' corners=' + corners + ' matrix=' + matrixVal);
    }
    const caps = h.children.filter((c) => c.classList.contains('w-cap'));
    if (h.dataset.frost === 'compact-nocap' && caps.length !== 0) throw Error(season + ' unexpected .w-cap on compact-nocap');
    if (h.dataset.frost !== 'compact-nocap' && caps.length !== 1) throw Error(season + ' expected 1 .w-cap on ' + h.dataset.frost);
  }
}

for (const s of ['spring', 'summer', 'autumn', 'winter', 'spring']) {
  events.state({data:{state:'disconnected', season:s}});
  assertSeason(s);
  events.state({data:{state:'connected', season:s}});
  assertSeason(s);
}

// Ручной выбор сезона в настройках синхронно обновляет стекло и шлёт season:set.
elements['season-choice'].value = 'autumn';
elements['season-choice'].handlers.change();
assertSeason('autumn');
if (!emitted.some(([ev, val]) => ev === 'season:set' && val === 'autumn')) {
  throw Error('manual season change did not emit season:set');
}
`
	f := filepath.Join(t.TempDir(), "frontend-seasonal-glass.cjs")
	if err := os.WriteFile(f, []byte(setup+string(script)+assertions), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("seasonal glass test failed: %s", out)
	}
}

func TestSeasonalCalendarAndSatellite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node не найден")
	}
	seasonJS, err := os.ReadFile(filepath.Join("frontend", "design", "season.js"))
	if err != nil {
		t.Fatal(err)
	}
	planetJS, err := os.ReadFile(filepath.Join("frontend", "design", "planet.js"))
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const window = { innerWidth: 360, innerHeight: 720, addEventListener(){}, MeridianSeason: null };
const document = { hidden: false, addEventListener(){} };
const performance = { now(){ return 1000; } };
function setTimeout(){ return 1; }
function clearTimeout(){}
function requestAnimationFrame(){ return 1; }
function cancelAnimationFrame(){}
class Path2D { moveTo(){} lineTo(){} closePath(){} }
` + string(seasonJS) + "\n" + string(planetJS) + `
const S = window.MeridianSeason;
const cases = [
  [2026, 0, 1, 'winter'],
  [2024, 1, 29, 'winter'],
  [2026, 1, 28, 'winter'],
  [2026, 2, 1, 'spring'],
  [2026, 4, 31, 'spring'],
  [2026, 5, 1, 'summer'],
  [2026, 7, 31, 'summer'],
  [2026, 8, 1, 'autumn'],
  [2026, 10, 30, 'autumn'],
  [2026, 11, 1, 'autumn'],
  [2026, 11, 2, 'winter'],
  [2026, 11, 31, 'winter'],
];
for (const [y, m, d, want] of cases) {
  const got = S.forDate(new Date(y, m, d));
  if (got !== want) throw Error('forDate ' + y + '-' + (m+1) + '-' + d + ' got ' + got + ', want ' + want);
}

const colors = [];
const gradStops = [];
const ctx = {
  setTransform(){}, clearRect(){}, save(){}, restore(){}, translate(){}, scale(){}, rotate(){},
  beginPath(){}, arc(){}, ellipse(){}, moveTo(){}, lineTo(){}, quadraticCurveTo(){}, bezierCurveTo(){}, closePath(){}, clip(){},
  stroke(){}, fillRect(){},
  fill(){ colors.push(this.fillStyle); },
  createRadialGradient(){
    return { addColorStop(_o, c){ gradStops.push(c); } };
  }
};
const canvas = { style:{}, setAttribute(){}, addEventListener(){}, getContext(){ return ctx; } };
const p = new window.MeridianPlanet(canvas, 220);
p.setState('connected');

const checks = [
  ['spring', '#7ee898', 'rgba(92, 214, 124, 0.72)'],
  ['summer', '#ffd86b', 'rgba(255, 208, 92, 0.78)'],
  ['autumn', '#de7a35', 'rgba(222, 122, 53, 0.75)'],
  ['winter', '#6F98FF', 'rgba(255,255,255,0.55)'],
];
for (const [season, wantCore, wantGlow] of checks) {
  colors.length = 0;
  gradStops.length = 0;
  p.setSeason(season);
  p.draw(1200);
  if (!colors.includes(wantCore)) throw Error(season + ' missing satellite/star core ' + wantCore + ' in ' + JSON.stringify(colors));
  if (!gradStops.includes(wantGlow)) throw Error(season + ' missing satellite/star glow ' + wantGlow + ' in ' + JSON.stringify(gradStops));
}
`
	f := filepath.Join(t.TempDir(), "season-calendar-sat.cjs")
	if err := os.WriteFile(f, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("seasonal calendar/satellite test failed: %s", out)
	}
}
