// Планета Meridian для настольных клиентов (Wails v3, HTML/CSS/JS).
//
// Геометрия и порядок слоёв соответствуют Planet.kt и WinterPlanet.kt
// на Android. На компьютере сезон определяется по местной дате.
//
// Подключение:
//   <canvas id="planet"></canvas>
//   <script src="planet.js"></script>
//   const p = new MeridianPlanet(document.getElementById('planet'), 220);
//   p.setState('off' | 'busy' | 'connected');
//   p.setEnabled(true | false);   // только курсор и доступность, рисунок тот же
//
// Нажатие обрабатывает приложение (click на canvas): off → подключить,
// busy → остановить подключение, connected → отключить.

(function () {
  'use strict';

  // Цвета — как Brand в Planet.kt.
  const BRAND = {
    space: '#000000',       // фон и «тело» сферы — всегда (решение владельца 26.09)
    edge: '#6F98FF',        // контур и точки при туннеле, спутник всегда
    meridian: '#525D80',    // меридианы при туннеле
    edgeOff: '#3A4358',     // контур и точки без связи
    meridianOff: '#272D3A', // меридианы без связи
  };

  const REST_PHASE = 1.274;     // 73°: при этой фазе сфера выглядит как логотип
  const SIXTY_DEG = 1.0472;     // три плоскости меридианов через 60°
  const MERIDIAN_SPEED = 0.33;  // рад/с, оборот ~19 с
  const SAT_SPEED_UP = 0.78;    // рад/с, спутник при туннеле, оборот ~8 с
  const SAT_SPEED_BUSY = 2.62;  // рад/с, спутник при подключении, оборот ~2,4 с
  const FLASH_WINDOW = 0.30;    // окно вспышки у полюса, в единицах |cos| орбиты

  // Звезда на орбите — дизайн H (веб-панель роутера), одинаково во
  // всех клиентах. Размеры в долях r.
  const STAR_RX = 1.44, STAR_RY = 0.27; // полуоси орбиты
  const STAR_SPEED = 0.52;              // рад/с, оборот ~12 с
  const STAR_SPIN = 0.6;                // поворот искры = θ·0.6
  const STAR_S = 0.115;                 // конец луча
  const STAR_Q = 0.145;                 // опорные точки кривых, в долях s
  const STAR_GLOW = 0.167;              // радиус свечения
  // Ширина холста в r: орбита со свечением занимает 2·(1.44+0.167) ≈ 3.21r;
  // 3.3r = 305 px влезает и при полосе прокрутки (360 − 2·16 − 8 = 320).
  const WIDTH_R = 3.3;
  // Высота холста в r: подсветка контура доходит до 1.45r, на 2.9r она
  // не обрезается прямыми краями (при 0.42 от 220 обрезалась сверху и снизу).
  const HEIGHT_R = 2.95;

  const SAT_THEME = {
    spring: { core: '#7ee898', glow: 'rgba(92, 214, 124, 0.72)' },
    summer: { core: '#ffd86b', glow: 'rgba(255, 208, 92, 0.78)' },
    autumn: { core: '#de7a35', glow: 'rgba(222, 122, 53, 0.75)' },
  };

  function winterDate(date) {
    const month = date.getMonth(), day = date.getDate();
    return (month === 11 && day >= 2) || month < 2;
  }

  class MeridianPlanet {
    constructor(canvas, sizePx, onWinterChange) {
      this.canvas = canvas;
      this.baseSize = sizePx || 220;
      this.state = 'off';
      this.enabled = true;
      // relay — решение владельца 25.09, уточнено 26.09: туннель поднят
      // через релей (белый режим) — контур, точки на полюсах, спутник и
      // меридианы рисуются чисто белым (#FFFFFF). Внутренность сферы
      // чёрная всегда, в любом режиме (как whiteNow в Planet.kt).
      this.relay = false;
      this.t = 0;          // секунды с начала движения, ноль в покое
      this.start = null;   // момент начала движения (performance.now)
      // Фаза спутника копится по кадрам, скорость плавно тянется к целевой:
      // t·speed при смене скорости перебрасывал спутник в другое место.
      this.satPhase = 0;
      this.satSpeed = SAT_SPEED_BUSY;
      this.lastFrame = 0;
      this.raf = 0;
      this.winter = null;
      this.season = '';
      this.seasonPreference = 'auto';
      this.inView = true;
      this._resize();
      window.addEventListener('resize', () => this._resize());
      canvas.addEventListener('mousemove', (ev) => {
        canvas.style.cursor = this.enabled && this.hit(ev) ? 'pointer' : 'default';
      });
      // Окно может неделями жить в трее. Пересчитываем полночь по местным
      // часам, в том числе после сна и смены часового пояса.
      let midnight;
      const refreshSeason = () => {
        const now = new Date();
        const season = window.MeridianSeason.resolve(this.seasonPreference, now);
        const active = season === 'winter';
        const changed = season !== this.season;
        this.season = season;
        if (active !== !!this.winter) {
          this.winter = active ? new WinterPlanet() : null;
          this.draw();
        }
        // Кнопка настроек и планета переключаются по одним часам.
        if (changed) this.draw();
        if (onWinterChange) onWinterChange(active, season);
        clearTimeout(midnight);
        const next = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1);
        midnight = setTimeout(refreshSeason, next - now);
        this._loop();
      };
      document.addEventListener('visibilitychange', refreshSeason);
      window.addEventListener('focus', refreshSeason);
      if ('IntersectionObserver' in window) {
        const view = new IntersectionObserver(entries => {
          this.inView = entries[entries.length - 1].isIntersecting;
          this._loop();
        });
        view.observe(canvas);
      }
      refreshSeason();
      this.refreshSeason = refreshSeason;
    }

    setSeason(preference) {
      const next = preference || 'auto';
      if (next === this.seasonPreference) return;
      this.seasonPreference = next;
      this.refreshSeason();
    }

    setEnabled(v) {
      this.enabled = !!v;
      if (!this.enabled) this.canvas.style.cursor = 'default';
      this._aria();
    }

    // setRelay — см. this.relay. Действует только пока state==='connected'
    // (draw() сама это учитывает) — звать можно в любой момент.
    setRelay(v) {
      v = !!v;
      if (v === this.relay) return;
      this.relay = v;
      this.draw();
    }

    setState(s) {
      if (s !== 'off' && s !== 'busy' && s !== 'connected') return;
      const wasMoving = this._moving();
      this.state = s;
      const moving = this._moving();
      // Как LaunchedEffect(moving) в Planet.kt: время сбрасывается ТОЛЬКО
      // при остановке. Переход busy → connected движение не прерывает.
      if (moving && !wasMoving) {
        this.start = performance.now();
        this.lastFrame = this.start;
      } else if (!moving && wasMoving) {
        this.t = 0;
        this.start = null;
        this.satPhase = 0;
        this.satSpeed = SAT_SPEED_BUSY;
      }
      if (moving !== wasMoving) this._loop();
      this.draw();
      this._aria();
    }

    _moving() { return this.state === 'busy' || this.state === 'connected'; }

    _aria() {
      const state = !this.enabled ? 'недоступно'
        : this.state === 'busy' ? 'подключаюсь'
        : this.state === 'connected' ? 'подключено' : 'отключено';
      this.canvas.setAttribute('role', 'button');
      this.canvas.setAttribute('aria-label', 'Планета Meridian, кнопка подключения: ' + state);
      this.canvas.setAttribute('aria-disabled', String(!this.enabled));
    }

    _width() { return Math.round(this.size * 0.42 * WIDTH_R); }
    _height() { return Math.round(this.size * 0.42 * HEIGHT_R); }

    // hit — нажатие попало в сферу (с запасом 1.1 r), а не в пустое место
    // по бокам холста, оставленное под орбиту.
    hit(ev) {
      const r = this.size * 0.42;
      const dx = ev.offsetX - this._width() / 2, dy = ev.offsetY - this._height() / 2;
      return dx * dx + dy * dy <= 1.21 * r * r;
    }

    _resize() {
      // Масштабируем геометрию, чтобы зона нажатия и орбита совпадали с рисунком.
      // При стандартных 360×720 сохраняем исходный диаметр.
      const width = window.innerWidth || 360, height = window.innerHeight || 720;
      const scale = Math.min(1.65, width / 360, height / 520, (width + height) / 1080);
      const dpr = window.devicePixelRatio || 1;
      const size = Math.round(this.baseSize * scale);
      if (this.size === size && this.dpr === dpr) return;
      this.size = size;
      this.dpr = dpr;
      this.canvas.style.width = this._width() + 'px';
      this.canvas.style.height = this._height() + 'px';
      this.canvas.width = Math.round(this._width() * dpr);
      this.canvas.height = Math.round(this._height() * dpr);
      this.ctx = this.canvas.getContext('2d');
      this.ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      this.draw();
    }

    // У снега и орбиты один цикл кадров, но независимые часы. Вне сезона
    // отключённая планета статична. В настройках и в трее кадры не нужны.
    _loop() {
      cancelAnimationFrame(this.raf);
      this.raf = 0;
      if (document.hidden || !this.inView || (!this._moving() && !this.season)) return;
      const tick = (now) => {
        this.raf = requestAnimationFrame(tick);
        if (this._moving()) {
          this.t = (now - this.start) / 1000;
          const dt = Math.max(0, (now - this.lastFrame) / 1000);
          const target = this.state === 'connected' ? SAT_SPEED_UP : SAT_SPEED_BUSY;
          this.satSpeed += (target - this.satSpeed) * Math.min(1, dt * 3);
          this.satPhase += this.satSpeed * dt;
        } else if (now - this.lastFrame < 1000 / 24) {
          return; // Для медленного снегопада достаточно 24 кадров/с.
        }
        this.lastFrame = now;
        this.draw(now);
      };
      this.raf = requestAnimationFrame(tick);
    }

    draw(now = performance.now()) {
      const g = this.ctx;
      if (!g) return;
      const W = this._width(), H = this._height();
      g.clearRect(0, 0, W, H);

      const cx = W / 2, cy = H / 2;
      const r = this.size * 0.42; // остаток по высоте — спутнику на контуре
      const connected = this.state === 'connected';
      const moving = this._moving();

      const white = connected && this.relay;
      const sphereColor = BRAND.space;
      const edgeColor = this.season === 'summer' ? '#ffd67b' : white ? '#FFFFFF' : connected ? BRAND.edge : BRAND.edgeOff;
      const meridianColor = white ? '#FFFFFF' : connected ? BRAND.meridian : BRAND.meridianOff;

      const edgeWidth = r * 0.045;
      const meridianWidth = r * 0.022;
      const dot = r * 0.075;
      const phase = REST_PHASE + this.t * MERIDIAN_SPEED;

      // Звезда — пока планета движется, как спутник (Planet.kt: moving).
      const satTheme = SAT_THEME[this.season] || null;
      const theta = this.t * STAR_SPEED;
      const starNear = Math.sin(theta) >= 0;
      if (moving) {
        orbitArc(g, cx, cy, r, true);
        if (!starNear) star(g, cx, cy, r, theta, satTheme);
      }

      // Мягкая подсветка контура (стекло, Planet.kt 0.1.209): свечение цветом
      // контура, 0 до 0.8r, 42% на контуре, 16% на 1.12r, 0 на 1.45r. Только
      // пока туннель работает. Внутренность потом закрывает тело сферы.
      if (connected) {
        const halo = r * 1.45;
        const hg = g.createRadialGradient(cx, cy, 0, cx, cy, halo);
        hg.addColorStop(0, withAlpha(edgeColor, 0));
        hg.addColorStop(0.80 / 1.45, withAlpha(edgeColor, 0));
        hg.addColorStop(1 / 1.45, withAlpha(edgeColor, 0.42));
        hg.addColorStop(1.12 / 1.45, withAlpha(edgeColor, 0.16));
        hg.addColorStop(1, withAlpha(edgeColor, 0));
        g.fillStyle = hg;
        g.beginPath();
        g.arc(cx, cy, halo, 0, Math.PI * 2);
        g.fill();
      }

      // Тело сферы.
      circle(g, cx, cy, r, sphereColor);
      if (this.winter) this.winter.snow(g, cx, cy, r, now / 1000);
      else if (this.season) drawSeasonInside(g, cx, cy, r, now / 1000, this.season);

      // Меридианы: эллипсы высотой 2r и шириной 2r·|cos(долгота)|.
      g.strokeStyle = meridianColor;
      g.lineWidth = meridianWidth;
      for (let i = 0; i < 3; i++) {
        const rx = r * Math.abs(Math.cos(phase + i * SIXTY_DEG));
        if (rx < meridianWidth) continue; // встал ребром
        g.beginPath();
        g.ellipse(cx, cy, rx, r, 0, 0, Math.PI * 2);
        g.stroke();
      }

      // Контур.
      g.strokeStyle = edgeColor;
      g.lineWidth = edgeWidth;
      g.beginPath();
      g.arc(cx, cy, r, 0, Math.PI * 2);
      g.stroke();
      if (this.winter) this.winter.ice(g, cx, cy, r);
      else if (this.season) drawSeasonBorder(g, cx, cy, r, now / 1000, this.season);

      // Точки на полюсах.
      circle(g, cx, cy - r, dot, edgeColor);
      circle(g, cx, cy + r, dot, edgeColor);

      // Спутник: бежит по контуру, всегда поверх. Быстро — подключение,
      // спокойно — туннель поднят.
      if (moving) {
        const orbit = this.satPhase;
        const co = Math.cos(orbit), so = Math.sin(orbit);
        const sx = cx + r * co, sy = cy + r * so;

        // Вспышка при встрече с полюсом.
        const toPole = Math.abs(co);
        if (toPole < FLASH_WINDOW) {
          const k = 1 - toPole / FLASH_WINDOW;
          const gk = k * k;
          const glow = dot * (2.4 + 2.2 * gk);
          const ay = so > 0 ? cy + r : cy - r; // южный полюс при sin > 0
          const grad = g.createRadialGradient(cx, ay, 0, cx, ay, glow);
          grad.addColorStop(0, 'rgba(255,255,255,' + (0.95 * gk) + ')');
          grad.addColorStop(0.5, 'rgba(255,255,255,' + (0.30 * gk) + ')');
          grad.addColorStop(1, 'rgba(255,255,255,0)');
          g.fillStyle = grad;
          g.beginPath();
          g.arc(cx, ay, glow, 0, Math.PI * 2);
          g.fill();
          circle(g, cx, ay, dot * 0.9, 'rgba(255,255,255,' + gk + ')');
        }

        if (satTheme) {
          const satGlow = dot * 2.2;
          const sg = g.createRadialGradient(sx, sy, 0, sx, sy, satGlow);
          sg.addColorStop(0, satTheme.glow);
          sg.addColorStop(1, 'rgba(0,0,0,0)');
          g.fillStyle = sg;
          g.beginPath();
          g.arc(sx, sy, satGlow, 0, Math.PI * 2);
          g.fill();
          circle(g, sx, sy, dot * 0.85, satTheme.core);
        } else {
          circle(g, sx, sy, dot * 0.85, edgeColor);
        }
      }

      if (moving) {
        orbitArc(g, cx, cy, r, false);
        if (starNear) star(g, cx, cy, r, theta, satTheme);
      }
    }
  }

  function drawSeasonInside(g, cx, cy, r, t, season) {
    g.save();
    g.beginPath(); g.arc(cx, cy, r * .96, 0, Math.PI * 2); g.clip();
    if (season === 'summer') {
      const glow = g.createRadialGradient(cx, cy, 0, cx, cy, r);
      glow.addColorStop(0, 'rgba(255,215,120,.58)');
      glow.addColorStop(.4, 'rgba(245,150,45,.18)');
      glow.addColorStop(1, 'rgba(245,150,45,0)');
      g.fillStyle = glow; g.fillRect(cx-r, cy-r, r*2, r*2);
      for (let i=0;i<18;i++) {
        const a=i*Math.PI/9+t*.02;
        g.strokeStyle='rgba(255,215,120,.12)'; g.lineWidth=r*.022;
        g.beginPath(); g.moveTo(cx,cy); g.lineTo(cx+Math.cos(a)*r,cy+Math.sin(a)*r); g.stroke();
      }
    } else {
      for (let i=0;i<24;i++) {
        const x=((i*71)%180-90)/100*r;
        const y=(((i*97+t*(season==='autumn'?8:2))%180)-90)/100*r;
        if (x*x+y*y>r*r*.8) continue;
        if (season === 'spring') {
          g.fillStyle='rgba(179,255,190,.65)'; g.beginPath(); g.arc(cx+x,cy+y,r*.012,0,Math.PI*2); g.fill();
        } else {
          g.save(); g.translate(cx+x,cy+y); g.rotate(i+t*.3);
          g.fillStyle=i%2?'#d9973e':'#f1be57'; g.beginPath(); g.ellipse(0,0,r*.027,r*.012,0,0,Math.PI*2); g.fill(); g.restore();
        }
      }
    }
    g.restore();
  }

  function drawSeasonBorder(g, cx, cy, r, t, season) {
    g.save(); g.translate(cx,cy);
    if (season === 'summer') {
      for(let i=0;i<50;i++) {
        const a=i*Math.PI*2/50, h=r*(.045+.035*(.5+.5*Math.sin(t*2+i*2)));
        g.save(); g.rotate(a); g.fillStyle=i%2?'rgba(255,177,49,.68)':'rgba(255,225,129,.8)';
        g.beginPath(); g.moveTo(-r*.027,-r*.98); g.quadraticCurveTo(-r*.012,-r-h*.55,0,-r-h); g.quadraticCurveTo(r*.022,-r-h*.35,r*.027,-r*.98); g.fill(); g.restore();
      }
    } else {
      g.strokeStyle=season==='spring'?'#65aa68':'#be8a3d'; g.lineWidth=r*.018;
      g.beginPath(); g.arc(0,0,r*1.005,0,Math.PI*2); g.stroke();
      for(let i=0;i<32;i++) {
        const a=i*Math.PI*2/32, x=Math.cos(a)*r, y=Math.sin(a)*r;
        g.save(); g.translate(x,y); g.rotate(a+(i%2?.6:-.6));
        g.fillStyle=season==='spring'?(i%2?'#8ed295':'#5eac69'):(i%2?'#f0bf5c':'#d99a43');
        g.beginPath(); g.ellipse(0,0,r*.043,r*.018,0,0,Math.PI*2); g.fill(); g.restore();
      }
      if(season==='spring') {
        g.save(); g.translate(-r*.66,-r*.75);
        for(let i=0;i<8;i++){g.rotate(Math.PI/4);g.fillStyle='#fff4f3';g.beginPath();g.ellipse(0,-r*.045,r*.017,r*.035,0,0,Math.PI*2);g.fill();}
        g.fillStyle='#f8ca53';g.beginPath();g.arc(0,0,r*.022,0,Math.PI*2);g.fill();g.restore();
      }
    }
    g.restore();
  }

  // Координаты зимних слоёв заданы для радиуса 100. Рельеф льда и
  // распределение снежинок неизменны при смене состояния и масштаба.
  class WinterPlanet {
    constructor() {
      let seed = 2142;
      const random = () => {
        seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
        return seed / 4294967296;
      };
      this.flakes = Array.from({length: 92}, () => {
        const depth = random();
        return {
          depth, x: random() * 190 - 95, phase: random() * 200,
          speed: 5 + depth * 6 + random() * 2,
        };
      });

      // Тонкая неровная кромка, полупрозрачное основание и светлая грань
      // каждой сосульки. У полюса оставляем просвет для синей/белой точки.
      this.rim = new Path2D();
      this.glaze = new Path2D();
      this.facets = new Path2D();
      const top = x => -Math.sqrt(10000 - x * x);
      for (const [left, right] of [[-68, -14], [9, 46], [51, 61]]) {
        this.rim.moveTo(left, top(left));
        this.glaze.moveTo(left, top(left));
        for (let x = left; x <= right; x++) {
          const y = top(x) - 1 - random() * 1.7;
          this.rim.lineTo(x, y);
          this.glaze.lineTo(x, y);
        }
        for (let x = right; x >= left; x--) {
          this.glaze.lineTo(x, top(x) + 2 + random() * 2);
        }
        this.glaze.closePath();
        for (let x = left + 3; x < right - 2; x += 6) {
          const tip = top(x) + 5 + random() * 10;
          this.glaze.moveTo(x - 2.7, top(x - 2));
          this.glaze.lineTo(x + 2, top(x + 2));
          this.glaze.lineTo(x + 0.5, tip);
          this.glaze.closePath();
          this.facets.moveTo(x - 1.6, top(x - 1) + 1);
          this.facets.lineTo(x + 0.5, tip - 1);
        }
      }
    }

    snow(g, cx, cy, r, seconds) {
      g.save();
      g.translate(cx, cy);
      g.scale(r / 100, r / 100);
      if (!this.haze) {
        this.haze = g.createRadialGradient(0, 0, 0, 0, 0, 100);
        this.haze.addColorStop(0, 'rgba(41,130,199,0)');
        this.haze.addColorStop(1, 'rgba(41,130,199,0.125)');
      }
      circle(g, 0, 0, 99, this.haze);
      g.strokeStyle = '#E0F6FF';
      g.lineWidth = 0.6;
      g.lineCap = 'round';
      for (let i = 0; i < this.flakes.length; i++) {
        const f = this.flakes[i], d = f.depth;
        const y = (f.phase + seconds * f.speed) % 200 - 100;
        const x = f.x + (2 + d * 3) * Math.sin(seconds * 0.53 + i * 2.4);
        // Снежинки растворяются до контура, за сферой их нет.
        const fade = Math.min(1, (95 - Math.sqrt(x * x + y * y)) / 12);
        if (fade <= 0) continue;
        g.globalAlpha = (0.32 + 0.62 * d) * fade;
        if (d > 0.83) circle(g, x, y, 2.5, 'rgba(145,205,255,0.14)');
        circle(g, x, y, 0.45 + d * 0.86, '#E0F6FF');
        if (i % 11 === 0) {
          g.beginPath();
          for (let a = 0; a < 3; a++) {
            const angle = a * SIXTY_DEG + i + seconds * 0.16;
            const dx = 2.8 * Math.cos(angle), dy = 2.8 * Math.sin(angle);
            g.moveTo(x - dx, y - dy);
            g.lineTo(x + dx, y + dy);
          }
          g.stroke();
        }
      }
      g.restore();
    }

    ice(g, cx, cy, r) {
      g.save();
      g.translate(cx, cy);
      g.scale(r / 100, r / 100);
      g.fillStyle = 'rgba(145,205,255,0.58)';
      g.fill(this.glaze);
      g.strokeStyle = 'rgba(224,246,255,0.85)';
      g.lineWidth = 0.65;
      g.stroke(this.facets);
      g.strokeStyle = 'rgba(224,246,255,0.94)';
      g.lineWidth = 1.2;
      g.lineCap = g.lineJoin = 'round';
      g.stroke(this.rim);
      g.restore();
    }
  }

  // orbitArc — верхняя (дальняя) дуга до сферы, нижняя (ближняя) после.
  function orbitArc(g, cx, cy, r, far) {
    g.save();
    g.strokeStyle = 'rgba(255,255,255,' + (far ? 0.10 : 0.16) + ')';
    g.lineWidth = r / 96;
    g.beginPath();
    g.ellipse(cx, cy, r * STAR_RX, r * STAR_RY, 0, far ? Math.PI : 0, far ? Math.PI * 2 : Math.PI);
    g.stroke();
    g.restore();
  }

  // star — четырёхлучевая искра со свечением (цвет по сезону); масштаб и прозрачность
  // по глубине (sin θ).
  function star(g, cx, cy, r, theta, satTheme) {
    const sn = Math.sin(theta);
    const x = cx + r * STAR_RX * Math.cos(theta);
    const y = cy + r * STAR_RY * sn;
    const m = 0.72 + 0.28 * sn;
    const alpha = sn >= 0 ? 1 : 0.55 + 0.45 * (1 + sn);
    g.save();
    g.globalAlpha = alpha;
    g.translate(x, y);
    g.scale(m, m);

    const glow = r * STAR_GLOW;
    const grad = g.createRadialGradient(0, 0, 0, 0, 0, glow);
    grad.addColorStop(0, satTheme ? satTheme.glow : 'rgba(255,255,255,0.55)');
    grad.addColorStop(1, 'rgba(255,255,255,0)');
    g.fillStyle = grad;
    g.beginPath();
    g.arc(0, 0, glow, 0, Math.PI * 2);
    g.fill();

    g.rotate(theta * STAR_SPIN);
    const s = r * STAR_S, q = s * STAR_Q;
    g.fillStyle = satTheme ? satTheme.core : '#FFFFFF';
    g.beginPath();
    g.moveTo(0, -s);
    g.bezierCurveTo(q, -q, q, -q, s, 0);
    g.bezierCurveTo(q, q, q, q, 0, s);
    g.bezierCurveTo(-q, q, -q, q, -s, 0);
    g.bezierCurveTo(-q, -q, -q, -q, 0, -s);
    g.closePath();
    g.fill();
    g.restore();
  }

  function withAlpha(hex, a) {
    const n = parseInt(hex.slice(1), 16);
    return 'rgba(' + (n >> 16) + ',' + ((n >> 8) & 255) + ',' + (n & 255) + ',' + a + ')';
  }

  function circle(g, x, y, rad, color) {
    g.fillStyle = color;
    g.beginPath();
    g.arc(x, y, rad, 0, Math.PI * 2);
    g.fill();
  }

  window.MeridianPlanet = MeridianPlanet;
})();
