'use strict';

/**
 * MetroPlayer — Zero-dependency Bilibili-feel HTML5 video player for Metro UI.
 * - Default native <video> engine with optional attachMedia(video, src, player) hook
 *   for hls.js / mpegts.js / dash.js.
 * - Dual skins: 'metro' (default, sharp corners + Metro theme tokens + little TV) | 'bilibili'.
 * - 3-tier preview: zero-CORS CSS sprite -> lazy shadow <video> real-time seek -> time/chapter bubble.
 * - Works on both file:// and http:// with zero global hijack or external requests.
 */
const MetroPlayer = (() => {
  const RATES = [2, 1.5, 1.25, 1, 0.75, 0.5];
  const LONGPRESS_RATES = [2, 2.5, 3, 4];
  const ASPECTS = [
    { id: 'auto', label: '自动' },
    { id: '4:3', label: '4:3' },
    { id: '16:9', label: '16:9' },
    { id: 'fill', label: '铺满' }
  ];
  const PLAY_MODES = [
    { id: 'next', label: '自动切集' },
    { id: 'pause', label: '播完暂停' },
    { id: 'loop', label: '单集循环' }
  ];

  // Official Bilibili nano 4.10.16 vector icons (trimmed, currentColor-aware)
  const SVG = {
    play: '<svg viewBox="0 0 22 22"><path d="M17.982 9.275 8.06 3.27A2.013 2.013 0 0 0 5 4.994v12.011a2.017 2.017 0 0 0 3.06 1.725l9.922-6.005a2.017 2.017 0 0 0 0-3.45z"/></svg>',
    pause: '<svg viewBox="0 0 22 22"><path d="M7 3a2 2 0 0 0-2 2v12a2 2 0 1 0 4 0V5a2 2 0 0 0-2-2zm8 0a2 2 0 0 0-2 2v12a2 2 0 1 0 4 0V5a2 2 0 0 0-2-2z"/></svg>',
    replay: '<svg viewBox="0 0 28 28"><path d="M14.158 6.212c-4.404 0-8.06 3.656-8.06 8.06s3.656 8.06 8.06 8.06c2.806 0 5.318-1.414 6.859-3.717.195-.392.708-.734 1.132-.734.765 0 1.413.594 1.413 1.413 0 .171-.033.307-.093.458a.605.605 0 0 0-.021.145l-.079.123c-1.981 3.096-5.382 5.026-9.096 5.026A10.728 10.728 0 0 1 3.5 14.273 10.73 10.73 0 0 1 14.273 3.5c2.591 0 5.021.919 6.921 2.532v-.549c0-.733.564-1.299 1.297-1.299a1.28 1.28 0 0 1 1.299 1.299v3.996a1.28 1.28 0 0 1-1.299 1.299h-3.996a1.278 1.278 0 0 1-1.297-1.299c0-.783.472-1.413 1.297-1.413h.787c-1.46-1.179-3.26-1.854-5.124-1.854z"/></svg>',
    next: '<svg viewBox="0 0 22 22"><path d="M16 5a1 1 0 0 0-1 1v4.615a1.431 1.431 0 0 0-.615-.829L7.21 5.23A1.439 1.439 0 0 0 5 6.445v9.11a1.44 1.44 0 0 0 2.21 1.215l7.175-4.555a1.436 1.436 0 0 0 .616-.828V16a1 1 0 0 0 2 0V6a1 1 0 0 0-1-1z"/></svg>',
    volume: '<svg viewBox="0 0 22 22"><path d="M10.188 4.65 6 8H5a2 2 0 0 0-2 2v2a2 2 0 0 0 2 2h1l4.188 3.35a.5.5 0 0 0 .812-.39V5.04a.498.498 0 0 0-.812-.39zm4.258-.872a1 1 0 0 0-.862 1.804 6.002 6.002 0 0 1-.007 10.838 1 1 0 0 0 .86 1.806A8.001 8.001 0 0 0 19 11a8.001 8.001 0 0 0-4.554-7.222z"/><path d="M15 11a3.998 3.998 0 0 0-2-3.465v6.93A3.998 3.998 0 0 0 15 11z"/></svg>',
    volumeOff: '<svg viewBox="0 0 22 22"><path d="M15 11a3.998 3.998 0 0 0-2-3.465v2.636l1.865 1.865A4.02 4.02 0 0 0 15 11z"/><path d="M13.583 5.583A5.998 5.998 0 0 1 17 11a6 6 0 0 1-.585 2.587l1.477 1.477a8.001 8.001 0 0 0-3.446-11.286 1 1 0 0 0-.863 1.805zm5.195 13.195-2.121-2.121-1.414-1.414-1.415-1.415L13 13l-2-2-3.889-3.889-3.889-3.889a.999.999 0 1 0-1.414 1.414L5.172 8H5a2 2 0 0 0-2 2v2a2 2 0 0 0 2 2h1l4.188 3.35a.5.5 0 0 0 .812-.39v-3.131l2.587 2.587-.01.005a1 1 0 0 0 .86 1.806c.215-.102.424-.214.627-.333l2.3 2.3a1.001 1.001 0 0 0 1.414-1.416zM11 5.04a.5.5 0 0 0-.813-.39L8.682 5.854 11 8.172V5.04z"/></svg>',
    setting: '<svg viewBox="0 0 22 22"><circle cx="11" cy="11" r="2"/><path d="M19.164 8.861 17.6 8.6a6.978 6.978 0 0 0-1.186-2.099l.574-1.533a1 1 0 0 0-.436-1.217l-1.997-1.153a1.001 1.001 0 0 0-1.272.23l-1.008 1.225a7.04 7.04 0 0 0-2.55.001L8.716 2.829a1 1 0 0 0-1.272-.23L5.447 3.751a1 1 0 0 0-.436 1.217l.574 1.533A6.997 6.997 0 0 0 4.4 8.6l-1.564.261A.999.999 0 0 0 2 9.847v2.306c0 .489.353.906.836.986l1.613.269a7 7 0 0 0 1.228 2.075l-.558 1.487a1 1 0 0 0 .436 1.217l1.997 1.153c.423.244.961.147 1.272-.23l1.04-1.263a7.089 7.089 0 0 0 2.272 0l1.04 1.263a1 1 0 0 0 1.272.23l1.997-1.153a1 1 0 0 0 .436-1.217l-.557-1.487c.521-.61.94-1.31 1.228-2.075l1.613-.269a.999.999 0 0 0 .835-.986V9.847a.999.999 0 0 0-.836-.986zM11 15a4 4 0 1 1 0-8 4 4 0 0 1 0 8z"/></svg>',
    pip: '<svg viewBox="0 0 22 22"><g fill="currentColor" fill-rule="evenodd"><path d="M17 4a2 2 0 0 1 2 2v6h-2V6.8a.8.8 0 0 0-.8-.8H4.8a.8.8 0 0 0-.794.7L4 6.8v8.4a.8.8 0 0 0 .7.794l.1.006H11v2H4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h13z"/><rect width="8" height="6" x="13" y="14" rx="1"/></g></svg>',
    wide: '<svg viewBox="0 0 22 22"><path d="M18 4H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2zm-9.404 8.773a.5.5 0 0 1 0 .707l-.707.707a.5.5 0 0 1-.707 0l-2.828-2.828a.5.5 0 0 1 0-.707l2.828-2.828a.5.5 0 0 1 .707 0l.707.707a.5.5 0 0 1 0 .707l-1.768 1.768 1.768 1.767zm9.05-1.414-2.828 2.828a.5.5 0 0 1-.707 0l-.707-.707a.5.5 0 0 1 0-.707l1.768-1.768-1.768-1.768a.5.5 0 0 1 0-.707l.707-.707a.5.5 0 0 1 .707 0l2.828 2.828a.502.502 0 0 1 0 .708z"/></svg>',
    wideOff: '<svg viewBox="0 0 22 22"><path d="M18 4H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2zm-8.404 7.359-2.828 2.828a.5.5 0 0 1-.707 0l-.707-.707a.5.5 0 0 1 0-.707l1.768-1.768-1.768-1.767a.5.5 0 0 1 0-.707l.707-.707a.5.5 0 0 1 .707 0l2.828 2.828a.5.5 0 0 1 0 .707zm7.05 1.414a.5.5 0 0 1 0 .707l-.707.707a.5.5 0 0 1-.707 0l-2.828-2.828a.5.5 0 0 1 0-.707l2.828-2.828a.5.5 0 0 1 .707 0l.707.707a.5.5 0 0 1 0 .707l-1.768 1.768 1.768 1.767z"/></svg>',
    web: '<svg viewBox="0 0 22 22"><path d="M18 4H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2zM8 15.5a.5.5 0 0 1-.5.5h-3a.5.5 0 0 1-.5-.5v-3a.5.5 0 0 1 .5-.5h1a.5.5 0 0 1 .5.5V14h1.5a.5.5 0 0 1 .5.5v1zm0-8a.5.5 0 0 1-.5.5H6v1.5a.5.5 0 0 1-.5.5h-1a.5.5 0 0 1-.5-.5v-3a.5.5 0 0 1 .5-.5h3a.5.5 0 0 1 .5.5v1zm10 8a.5.5 0 0 1-.5.5h-3a.5.5 0 0 1-.5-.5v-1a.5.5 0 0 1 .5-.5H16v-1.5a.5.5 0 0 1 .5-.5h1a.5.5 0 0 1 .5.5v3zm0-6a.5.5 0 0 1-.5.5h-1a.5.5 0 0 1-.5-.5V8h-1.5a.5.5 0 0 1-.5-.5v-1a.5.5 0 0 1 .5-.5h3a.5.5 0 0 1 .5.5v3z"/></svg>',
    webOff: '<svg viewBox="0 0 22 22"><path d="M18 4H4a2 2 0 0 0-2 2v10a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2zM8 15.5a.5.5 0 0 1-.5.5h-1a.5.5 0 0 1-.5-.5V14H4.5a.5.5 0 0 1-.5-.5v-1a.5.5 0 0 1 .5-.5h3a.5.5 0 0 1 .5.5v3zm0-6a.5.5 0 0 1-.5.5h-3a.5.5 0 0 1-.5-.5v-1a.5.5 0 0 1 .5-.5H6V6.5a.5.5 0 0 1 .5-.5h1a.5.5 0 0 1 .5.5v3zm10 4a.5.5 0 0 1-.5.5H16v1.5a.5.5 0 0 1-.5.5h-1a.5.5 0 0 1-.5-.5v-3a.5.5 0 0 1 .5-.5h3a.5.5 0 0 1 .5.5v1zm0-4a.5.5 0 0 1-.5.5h-3a.5.5 0 0 1-.5-.5v-3a.5.5 0 0 1 .5-.5h1a.5.5 0 0 1 .5.5V8h1.5a.5.5 0 0 1 .5.5v1z"/></svg>',
    full: '<svg viewBox="0 0 22 22"><path d="M9 3H4a1 1 0 0 0-1 1v5a1 1 0 0 0 2 0V5h4a1 1 0 0 0 0-2zm9 9a1 1 0 0 0-1 1v4h-4a1 1 0 0 0 0 2h5a1 1 0 0 0 1-1v-5a1 1 0 0 0-1-1z"/></svg>',
    fullOff: '<svg viewBox="0 0 22 22"><path d="M9 3a1 1 0 0 0-1 1v4H4a1 1 0 0 0 0 2h5a1 1 0 0 0 1-1V4a1 1 0 0 0-1-1zm9 9h-5a1 1 0 0 0-1 1v5a1 1 0 0 0 2 0v-4h4a1 1 0 0 0 0-2z"/></svg>',
    thumb: '<svg viewBox="0 0 22 22"><path d="M16.118 3.667h.382a3.667 3.667 0 0 1 3.667 3.667v7.333a3.667 3.667 0 0 1-3.667 3.667h-11a3.667 3.667 0 0 1-3.667-3.667V7.333A3.667 3.667 0 0 1 5.5 3.666h.382L4.95 2.053a1.1 1.1 0 0 1 1.906-1.1l1.567 2.714h5.156L15.146.953a1.101 1.101 0 0 1 1.906 1.1l-.934 1.614z" fill="#333"/><path d="M5.561 5.194h10.878a2.2 2.2 0 0 1 2.2 2.2v7.211a2.2 2.2 0 0 1-2.2 2.2H5.561a2.2 2.2 0 0 1-2.2-2.2V7.394a2.2 2.2 0 0 1 2.2-2.2z" fill="#fff"/><path d="M6.967 8.556a1.1 1.1 0 0 1 1.1 1.1v2.689a1.1 1.1 0 1 1-2.2 0V9.656a1.1 1.1 0 0 1 1.1-1.1zm8.066 0a1.1 1.1 0 0 1 1.1 1.1v2.689a1.1 1.1 0 1 1-2.2 0V9.656a1.1 1.1 0 0 1 1.1-1.1z" fill="#333"/></svg>',
    tvPlay: '<svg viewBox="0 0 60 58" fill="none"><path fill="#fff" fill-rule="evenodd" d="M20.76 2.133a2.917 2.917 0 0 0-4.854 3.235L18.861 9.8c-3.32.135-6.085.317-8.296.5C5.33 10.736 1.3 14.82.81 19.997c-.354 3.73-.705 8.677-.705 13.65 0 4.974.351 9.921.705 13.65.49 5.177 4.52 9.262 9.756 9.696 4.34.36 10.818.717 19.435.717 8.617 0 15.095-.357 19.435-.717 5.236-.434 9.266-4.52 9.756-9.695.354-3.73.705-8.677.705-13.65 0-4.974-.351-9.922-.705-13.651-.49-5.176-4.52-9.261-9.756-9.695-2.21-.184-4.976-.366-8.296-.501l2.954-4.432a2.917 2.917 0 1 0-4.853-3.235l-4.988 7.48a298.652 298.652 0 0 0-8.504 0l-4.988-7.48Zm19.084 28.356c2.43 1.403 2.43 4.911 0 6.315L26.719 44.38c-2.43 1.404-5.469-.35-5.469-3.157V26.069c0-2.807 3.038-4.561 5.469-3.158l13.125 7.578Z" clip-rule="evenodd"/></svg>',
    enter: '<svg viewBox="0 0 16 16"><path d="m9.188 7.999-3.359 3.359a.75.75 0 1 0 1.061 1.061l3.889-3.889a.75.75 0 0 0 0-1.061L6.89 3.58a.75.75 0 1 0-1.061 1.061l3.359 3.358z"/></svg>',
    back: '<svg viewBox="0 0 16 16"><path d="m6.811 8.001 3.359-3.359a.75.75 0 1 0-1.061-1.061L5.22 7.471a.75.75 0 0 0 0 1.061l3.889 3.888a.75.75 0 1 0 1.061-1.061L6.811 8.001z"/></svg>',
    close: '<svg viewBox="0 0 16 16"><path d="m8 6.939 3.182-3.182a.75.75 0 1 1 1.061 1.061L9.061 8l3.182 3.182a.75.75 0 1 1-1.061 1.061L8 9.061l-3.182 3.182a.75.75 0 1 1-1.061-1.061L6.939 8 3.757 4.818a.75.75 0 1 1 1.061-1.061L8 6.939z"/></svg>'
  };

  function clamp(v, min, max) {
    return v < min ? min : v > max ? max : v;
  }

  function formatTime(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const r = s % 60;
    const pad = n => (n < 10 ? '0' + n : '' + n);
    return h > 0 ? `${h}:${pad(m)}:${pad(r)}` : `${pad(m)}:${pad(r)}`;
  }

  function parseTimeInput(raw) {
    const str = String(raw || '').trim().replace(/[：]/g, ':');
    if (!str) return null;
    if (/^\d+(\.\d+)?$/.test(str)) return Number(str);
    const parts = str.split(':').map(Number);
    if (parts.some(n => !Number.isFinite(n) || n < 0)) return null;
    if (parts.length === 2) return parts[0] * 60 + parts[1];
    if (parts.length === 3) return parts[0] * 3600 + parts[1] * 60 + parts[2];
    return null;
  }

  function esc(s) {
    return String(s ?? '').replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  }

  function cssUrl(u) {
    return `url("${String(u).replace(/["\\]/g, '\\$&')}")`;
  }

  function storageRead(key, fallback) {
    try {
      const v = localStorage.getItem(key);
      return v ? JSON.parse(v) : fallback;
    } catch {
      return fallback;
    }
  }

  function storageWrite(key, value) {
    try { localStorage.setItem(key, JSON.stringify(value)); } catch {}
  }

  function isTypingTarget(el) {
    if (!el) return false;
    const tag = el.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable;
  }

  function getFullscreenEl() {
    return document.fullscreenElement || document.webkitFullscreenElement || null;
  }

  class Player {
    constructor(container, options = {}) {
      this.host = typeof container === 'string' ? document.querySelector(container) : container;
      if (!this.host) throw new Error('MetroPlayer: container not found');

      this.opts = Object.assign({
        src: '',
        poster: '',
        title: '',
        showTitle: 'fullscreen', // 'fullscreen' | 'always' | 'never'
        skin: 'metro',           // 'metro' | 'bilibili'
        mascot: true,            // little TV thumb & pause watermark
        autoplay: false,
        loop: false,
        muted: false,
        volume: 1,
        playbackRate: 1,
        rates: RATES,
        seekStep: 5,
        longPressRate: 3,
        playMode: 'next',        // 'next' | 'pause' | 'loop'
        aspect: 'auto',          // 'auto' | '4:3' | '16:9' | 'fill'
        mirror: false,
        preview: 'auto',         // 'auto' | 'sprite' | 'video' | 'none'
        chapters: [],
        sprites: null,
        hasPrev: false,
        hasNext: false,
        resumeKey: '',
        rememberPosition: true,
        persistPrefs: true,
        storagePrefix: 'metro_player',
        globalHotkeys: true,
        showWidescreen: true,
        showWebFullscreen: true,
        showPip: true,
        allowSkinSwitch: true,
        attachMedia: null,       // (video, src, player) => cleanupFn | void
        onPrev: null,
        onNext: null
      }, options);

      this._events = new Map();
      this._cleanups = [];
      this._mediaCleanup = null;
      this._destroyed = false;

      // Persistent user prefs
      const prefKey = `${this.opts.storagePrefix}_prefs_v1`;
      const savedPrefs = this.opts.persistPrefs ? storageRead(prefKey, {}) : {};
      this._prefKey = prefKey;
      this._posKey = `${this.opts.storagePrefix}_pos_v1`;

      this.state = {
        src: '',
        durationHint: 0,
        title: this.opts.title || '',
        skin: this.opts.skin === 'bilibili' ? 'bilibili' : 'metro',
        mascot: this.opts.mascot !== false,
        volume: Number.isFinite(savedPrefs.volume) ? clamp(savedPrefs.volume, 0, 1) : clamp(this.opts.volume, 0, 1),
        muted: typeof savedPrefs.muted === 'boolean' ? savedPrefs.muted : Boolean(this.opts.muted),
        rate: clamp(Number(this.opts.playbackRate) || 1, 0.25, 4),
        longPressRate: LONGPRESS_RATES.includes(savedPrefs.longPressRate) ? savedPrefs.longPressRate : this.opts.longPressRate,
        playMode: PLAY_MODES.some(m => m.id === savedPrefs.playMode) ? savedPrefs.playMode : (this.opts.loop ? 'loop' : this.opts.playMode),
        aspect: this.opts.aspect || 'auto',
        mirror: Boolean(this.opts.mirror),
        lightsOff: false,
        widescreen: false,
        webFullscreen: false,
        fullscreen: false,
        hasPrev: Boolean(this.opts.hasPrev),
        hasNext: Boolean(this.opts.hasNext),
        chapters: [],
        segments: [],
        activeChapterIdx: -1,
        sprites: null,
        preview: this.opts.preview || 'auto',
        resumeKey: this.opts.resumeKey || '',
        draggingProgress: false,
        draggingVolume: false,
        editingTime: false,
        hoverPopup: null,
        settingPage: 'main',
        engineLabel: 'HTML5 Native'
      };

      // Timers & preview decode state
      this._hideTimer = 0;
      this._popupTimer = 0;
      this._clickTimer = 0;
      this._hintTimer = 0;
      this._statsTimer = 0;
      this._clockTimer = 0;
      this._lastPosSave = 0;
      this._longPressTimer = 0;
      this._longPressActive = false;
      this._savedRateLP = 1;
      this._wasPausedLP = false;
      this._pendingResumeSec = 0;
      this._resumedThisLoad = false;

      // Shadow <video> preview decode state
      this._pvLoadedSrc = '';
      this._pvSeeking = false;
      this._pvPendingTime = null;
      this._pvLastDecoded = -999;
      this._pvWatchdog = 0;

      this._buildDom();
      this._bindEvents();
      this._applyInitialState();

      if (this.opts.src) {
        this.load({
          src: this.opts.src,
          poster: this.opts.poster,
          title: this.opts.title,
          chapters: this.opts.chapters,
          sprites: this.opts.sprites,
          resumeKey: this.opts.resumeKey,
          hasPrev: this.opts.hasPrev,
          hasNext: this.opts.hasNext,
          autoplay: this.opts.autoplay
        });
      }

      this._emit('ready', this);
    }

    /* ── Events ───────────────────────────────────────────────────────────── */
    on(event, fn) {
      if (!this._events.has(event)) this._events.set(event, new Set());
      this._events.get(event).add(fn);
      return this;
    }

    off(event, fn) {
      const set = this._events.get(event);
      if (set) set.delete(fn);
      return this;
    }

    _emit(event, payload) {
      const set = this._events.get(event);
      if (!set) return;
      for (const fn of set) {
        try { fn(payload, this); } catch (err) { console.error('[MetroPlayer]', err); }
      }
    }

    _listen(target, type, handler, opts) {
      target.addEventListener(type, handler, opts);
      this._cleanups.push(() => target.removeEventListener(type, handler, opts));
    }

    /* ── DOM Construction ─────────────────────────────────────────────────── */
    _buildDom() {
      const root = document.createElement('div');
      root.className = 'mp-root';
      root.tabIndex = 0;
      root.dataset.skin = this.state.skin;
      root.dataset.screen = 'normal';
      root.dataset.state = 'idle';
      root.dataset.ctrlHidden = 'false';
      root.dataset.mascot = this.state.mascot ? 'true' : 'false';
      root.dataset.showTitle = this.opts.showTitle || 'fullscreen';

      root.innerHTML = `
        <div class="mp-stage">
          <video class="mp-video" playsinline preload="metadata"></video>
          <div class="mp-top-bar">
            <div class="mp-top-title"></div>
            <div class="mp-top-clock"></div>
          </div>
          <div class="mp-speed-badge" aria-live="polite">
            <span class="mp-speed-arrows"><i></i><i></i><i></i></span>
            <span class="mp-speed-text">3.0x 倍速播放中</span>
          </div>
          <div class="mp-center-hint" aria-live="polite"></div>
          <div class="mp-buffering" aria-label="缓冲中"></div>
          <div class="mp-pause-mark" title="播放">${SVG.tvPlay}</div>
          <div class="mp-toast-stack"></div>
          <div class="mp-control-mask"></div>
          <div class="mp-shadow-progress">
            <div class="mp-shadow-buffer"></div>
            <div class="mp-shadow-current"></div>
          </div>
          <div class="mp-controls">
            <div class="mp-tooltip"></div>
            <div class="mp-progress-wrap">
              <div class="mp-preview-popup">
                <div class="mp-preview-card">
                  <div class="mp-preview-media" hidden>
                    <div class="mp-preview-sprite" hidden></div>
                    <video class="mp-preview-video" muted playsinline preload="auto" hidden></video>
                    <div class="mp-preview-time">00:00</div>
                  </div>
                  <div class="mp-preview-chapter"></div>
                  <div class="mp-preview-time mp-preview-time-fallback" hidden>00:00</div>
                </div>
              </div>
              <div class="mp-progress-indicator">
                <div class="mp-ind-down"></div>
                <div class="mp-ind-up"></div>
              </div>
              <div class="mp-progress-track"></div>
              <div class="mp-progress-thumb">
                <span class="mp-thumb-icon">${SVG.thumb}</span>
                <span class="mp-thumb-dot" hidden></span>
              </div>
            </div>
            <div class="mp-control-bottom">
              <div class="mp-bottom-left">
                <button class="mp-btn mp-btn-prev" type="button" data-tip="上一集 ([)" hidden>${SVG.next}</button>
                <button class="mp-btn mp-btn-play" type="button" data-tip="播放 (Space)">${SVG.play}</button>
                <button class="mp-btn mp-btn-next" type="button" data-tip="下一集 (])" hidden>${SVG.next}</button>
                <div class="mp-time-box" data-tip="点击输入时间跳转">
                  <span class="mp-time-label"><span class="mp-time-cur">00:00</span><span class="mp-time-div">/</span><span class="mp-time-dur">00:00</span></span>
                  <input class="mp-time-input" type="text" autocomplete="off" spellcheck="false" hidden>
                </div>
                <div class="mp-ctrl-item mp-viewpoint" data-popup="viewpoint" hidden>
                  <button class="mp-vp-trigger" type="button">
                    <span class="mp-vp-prefix">章节 ·</span>
                    <span class="mp-vp-name"></span>
                    <span class="mp-vp-arrow">${SVG.enter}</span>
                  </button>
                  <div class="mp-popup mp-vp-popup"><div class="mp-vp-scroll"><ul class="mp-vp-list"></ul></div></div>
                </div>
              </div>
              <div class="mp-bottom-right">
                <div class="mp-ctrl-item mp-rate" data-popup="rate">
                  <button class="mp-btn-text mp-rate-label" type="button">倍速</button>
                  <div class="mp-popup mp-rate-popup">
                    <ul class="mp-rate-list">${(Array.isArray(this.opts.rates) && this.opts.rates.length ? this.opts.rates : RATES).map(r => `<li class="mp-rate-item" data-rate="${r}">${r.toFixed(r % 1 === 0 ? 1 : (r * 100) % 10 === 0 ? 1 : 2)}x</li>`).join('')}</ul>
                  </div>
                </div>
                <div class="mp-ctrl-item mp-volume" data-popup="volume">
                  <button class="mp-btn mp-btn-volume" type="button">${SVG.volume}</button>
                  <div class="mp-popup mp-volume-popup">
                    <div class="mp-volume-num">100</div>
                    <div class="mp-volume-slider">
                      <div class="mp-volume-track">
                        <div class="mp-volume-fill"></div>
                        <div class="mp-volume-dot"></div>
                      </div>
                    </div>
                  </div>
                </div>
                <div class="mp-ctrl-item mp-setting" data-popup="setting">
                  <button class="mp-btn mp-btn-setting" type="button">${SVG.setting}</button>
                  <div class="mp-popup mp-setting-popup" data-page="main" style="width:146px;height:140px">
                    <div class="mp-setting-pages">
                      <div class="mp-setting-page mp-setting-main">
                        <div class="mp-setting-row" role="switch" tabindex="0" data-setting="mirror" aria-checked="false">
                          <span>镜像画面</span><span class="mp-switch"></span>
                        </div>
                        <div class="mp-setting-row" role="switch" tabindex="0" data-setting="loop" aria-checked="false">
                          <span>单集循环</span><span class="mp-switch"></span>
                        </div>
                        <div class="mp-setting-row" role="switch" tabindex="0" data-setting="autonext" aria-checked="true">
                          <span>自动连播</span><span class="mp-switch"></span>
                        </div>
                        <button class="mp-setting-nav mp-setting-more-btn" type="button">
                          <span>更多播放设置</span>${SVG.enter}
                        </button>
                      </div>
                      <div class="mp-setting-page mp-setting-more">
                        <button class="mp-setting-nav mp-setting-back" type="button">${SVG.back}<span>更多播放设置</span></button>
                        <div class="mp-setting-group">
                          <div class="mp-setting-label">播放方式</div>
                          <div class="mp-radio-grid cols-3" data-group="playMode">
                            ${PLAY_MODES.map(m => `<button class="mp-radio-btn" type="button" data-val="${m.id}">${m.label}</button>`).join('')}
                          </div>
                        </div>
                        <div class="mp-setting-group">
                          <div class="mp-setting-label">视频比例</div>
                          <div class="mp-radio-grid cols-4" data-group="aspect">
                            ${ASPECTS.map(a => `<button class="mp-radio-btn" type="button" data-val="${a.id}">${a.label}</button>`).join('')}
                          </div>
                        </div>
                        <div class="mp-setting-group">
                          <div class="mp-setting-label">长按 → 倍速</div>
                          <div class="mp-radio-grid cols-4" data-group="longPressRate">
                            ${LONGPRESS_RATES.map(r => `<button class="mp-radio-btn" type="button" data-val="${r}">${r.toFixed(1)}x</button>`).join('')}
                          </div>
                        </div>
                        <div class="mp-setting-group">
                          <div class="mp-setting-label">其他</div>
                          <div class="mp-check-row">
                            <div class="mp-check-item" role="checkbox" tabindex="0" data-check="lightsOff" aria-checked="false">
                              <span class="mp-check-box"></span><span>关灯模式</span>
                            </div>
                          </div>
                        </div>
                      </div>
                    </div>
                  </div>
                </div>
                <button class="mp-btn mp-btn-pip" type="button" data-tip="画中画">${SVG.pip}</button>
                <button class="mp-btn mp-btn-wide" type="button" data-tip="宽屏模式 (T)">${SVG.wide}</button>
                <button class="mp-btn mp-btn-web" type="button" data-tip="网页全屏 (W)">${SVG.web}</button>
                <button class="mp-btn mp-btn-full" type="button" data-tip="进入全屏 (F)">${SVG.full}</button>
              </div>
            </div>
          </div>
          <ul class="mp-contextmenu"></ul>
          <div class="mp-dialog mp-stats-dialog" hidden>
            <div class="mp-dialog-head"><span>视频统计信息</span><button class="mp-dialog-close" type="button" title="关闭">${SVG.close}</button></div>
            <div class="mp-dialog-body mp-stats-body"></div>
          </div>
          <div class="mp-dialog mp-hotkeys-dialog" hidden>
            <div class="mp-dialog-head"><span>快捷键说明</span><button class="mp-dialog-close" type="button" title="关闭">${SVG.close}</button></div>
            <div class="mp-dialog-body">
              <div class="mp-key-row"><span>播放 / 暂停</span><span class="mp-kbd">Space / K</span></div>
              <div class="mp-key-row"><span>快退 / 快进 ${this.opts.seekStep} 秒</span><span class="mp-kbd">← / →</span></div>
              <div class="mp-key-row"><span>长按倍速快进</span><span class="mp-kbd">长按 →</span></div>
              <div class="mp-key-row"><span>音量增减</span><span class="mp-kbd">↑ / ↓</span></div>
              <div class="mp-key-row"><span>静音切换</span><span class="mp-kbd">M</span></div>
              <div class="mp-key-row"><span>上一集 / 下一集</span><span class="mp-kbd">[ / ]</span></div>
              <div class="mp-key-row"><span>宽屏 / 网页全屏 / 全屏</span><span class="mp-kbd">T / W / F</span></div>
              <div class="mp-key-row"><span>双击画面</span><span class="mp-kbd">全屏切换</span></div>
            </div>
          </div>
        </div>
      `;

      this.host.innerHTML = '';
      this.host.appendChild(root);

      const q = sel => root.querySelector(sel);
      this.el = {
        root,
        stage: q('.mp-stage'),
        video: q('.mp-video'),
        topTitle: q('.mp-top-title'),
        topClock: q('.mp-top-clock'),
        speedText: q('.mp-speed-text'),
        centerHint: q('.mp-center-hint'),
        pauseMark: q('.mp-pause-mark'),
        toastStack: q('.mp-toast-stack'),
        controls: q('.mp-controls'),
        tooltip: q('.mp-tooltip'),
        shadowBuf: q('.mp-shadow-buffer'),
        shadowCur: q('.mp-shadow-current'),
        progressWrap: q('.mp-progress-wrap'),
        progressTrack: q('.mp-progress-track'),
        progressThumb: q('.mp-progress-thumb'),
        thumbIcon: q('.mp-thumb-icon'),
        thumbDot: q('.mp-thumb-dot'),
        indicator: q('.mp-progress-indicator'),
        previewPopup: q('.mp-preview-popup'),
        previewCard: q('.mp-preview-card'),
        previewMedia: q('.mp-preview-media'),
        previewSprite: q('.mp-preview-sprite'),
        previewVideo: q('.mp-preview-video'),
        previewChapter: q('.mp-preview-chapter'),
        previewTime: q('.mp-preview-media .mp-preview-time'),
        previewTimeFallback: q('.mp-preview-time-fallback'),
        btnPrev: q('.mp-btn-prev'),
        btnPlay: q('.mp-btn-play'),
        btnNext: q('.mp-btn-next'),
        timeBox: q('.mp-time-box'),
        timeLabel: q('.mp-time-label'),
        timeCur: q('.mp-time-cur'),
        timeDur: q('.mp-time-dur'),
        timeInput: q('.mp-time-input'),
        viewpoint: q('.mp-viewpoint'),
        vpTrigger: q('.mp-vp-trigger'),
        vpName: q('.mp-vp-name'),
        vpList: q('.mp-vp-list'),
        rateCtrl: q('.mp-rate'),
        rateLabel: q('.mp-rate-label'),
        rateList: q('.mp-rate-list'),
        volCtrl: q('.mp-volume'),
        btnVol: q('.mp-btn-volume'),
        volNum: q('.mp-volume-num'),
        volSlider: q('.mp-volume-slider'),
        volTrack: q('.mp-volume-track'),
        volFill: q('.mp-volume-fill'),
        volDot: q('.mp-volume-dot'),
        settingCtrl: q('.mp-setting'),
        btnSetting: q('.mp-btn-setting'),
        settingPopup: q('.mp-setting-popup'),
        settingMain: q('.mp-setting-main'),
        settingMore: q('.mp-setting-more'),
        btnPip: q('.mp-btn-pip'),
        btnWide: q('.mp-btn-wide'),
        btnWeb: q('.mp-btn-web'),
        btnFull: q('.mp-btn-full'),
        ctxMenu: q('.mp-contextmenu'),
        statsDialog: q('.mp-stats-dialog'),
        statsBody: q('.mp-stats-body'),
        hotkeysDialog: q('.mp-hotkeys-dialog')
      };

      // Shared lights-off backdrop attached to body on demand
      this._lightsBackdrop = null;
    }

    _applyInitialState() {
      const { el, state, opts } = this;
      el.video.volume = state.volume;
      el.video.muted = state.muted;
      el.video.playbackRate = state.rate;
      el.video.loop = state.playMode === 'loop';

      el.thumbIcon.hidden = !state.mascot;
      el.thumbDot.hidden = state.mascot;

      if (!opts.showWidescreen) el.btnWide.hidden = true;
      if (!opts.showWebFullscreen) el.btnWeb.hidden = true;
      if (!opts.showPip || !document.pictureInPictureEnabled) el.btnPip.hidden = true;

      this.setTitle(state.title);
      this.setAspect(state.aspect, true);
      this.setMirror(state.mirror, true);
      this._syncVolumeUi();
      this._syncRateUi();
      this._syncSettingUi();
      this._syncNavUi();
      this._renderSegments();
      this._updateClock();
      this._clockTimer = setInterval(() => this._updateClock(), 15000);
    }

    /* ── Event Wiring ─────────────────────────────────────────────────────── */
    _bindEvents() {
      const { el } = this;
      const v = el.video;

      // Video lifecycle events
      this._listen(v, 'loadedmetadata', () => {
        this._updateTimeUi();
        this._renderSegments();
        this._syncPreviewAspect();
        this._applyPendingResume();
      });
      this._listen(v, 'durationchange', () => {
        this._updateTimeUi();
        this._renderSegments();
      });
      this._listen(v, 'timeupdate', () => {
        if (!this.state.draggingProgress) this._updateTimeUi();
        this._maybeSavePosition(false);
        this._emit('timeupdate', { currentTime: v.currentTime, duration: v.duration || 0 });
      });
      this._listen(v, 'progress', () => this._updateBufferedUi());
      this._listen(v, 'play', () => {
        el.root.dataset.state = 'playing';
        el.root.dataset.buffering = 'false';
        el.btnPlay.innerHTML = SVG.pause;
        el.btnPlay.dataset.tip = '暂停 (Space)';
        this._scheduleHideControls();
        this._emit('play');
      });
      this._listen(v, 'pause', () => {
        if (!v.ended) {
          el.root.dataset.state = 'paused';
          el.btnPlay.innerHTML = SVG.play;
          el.btnPlay.dataset.tip = '播放 (Space)';
        }
        this._showControls(false);
        this._maybeSavePosition(true);
        this._emit('pause');
      });
      this._listen(v, 'ended', () => {
        el.root.dataset.state = 'ended';
        el.btnPlay.innerHTML = SVG.replay;
        el.btnPlay.dataset.tip = '重播 (Space)';
        this._clearSavedPosition();
        this._showControls(false);
        this._emit('ended');
        if (this.state.playMode === 'loop') {
          v.currentTime = 0;
          this.play();
        } else if (this.state.playMode === 'next' && this.state.hasNext) {
          this._triggerNext(true);
        }
      });
      this._listen(v, 'waiting', () => { el.root.dataset.buffering = 'true'; });
      this._listen(v, 'playing', () => { el.root.dataset.buffering = 'false'; });
      this._listen(v, 'canplay', () => { el.root.dataset.buffering = 'false'; });
      this._listen(v, 'volumechange', () => {
        this.state.volume = v.volume;
        this.state.muted = v.muted;
        this._syncVolumeUi();
        this._savePrefs();
        this._emit('volumechange', { volume: v.volume, muted: v.muted });
      });
      this._listen(v, 'ratechange', () => {
        if (!this._longPressActive) {
          this.state.rate = v.playbackRate;
          this._syncRateUi();
          this._emit('ratechange', { rate: v.playbackRate });
        }
      });
      this._listen(v, 'error', () => {
        el.root.dataset.buffering = 'false';
        this._emit('error', v.error);
      });

      // Stage click (single = play/pause, double = fullscreen)
      this._listen(el.stage, 'click', e => {
        if (this._isUiTarget(e.target)) return;
        const hadMenu = el.ctxMenu.classList.contains('is-open');
        this._closeContextMenu();
        this._closePopup();
        el.root.focus({ preventScroll: true });
        if (hadMenu) return;
        if (this._clickTimer) {
          clearTimeout(this._clickTimer);
          this._clickTimer = 0;
          this.toggleFullscreen();
        } else {
          this._clickTimer = setTimeout(() => {
            this._clickTimer = 0;
            this.togglePlay();
          }, 190);
        }
      });

      this._listen(el.pauseMark, 'click', e => {
        e.stopPropagation();
        this.play();
      });

      // Control visibility on pointer activity
      this._listen(el.root, 'pointermove', () => {
        this._showControls(true);
      });
      this._listen(el.root, 'pointerleave', () => {
        if (!v.paused && !this.state.draggingProgress && !this.state.editingTime) {
          clearTimeout(this._hideTimer);
          this._hideTimer = setTimeout(() => this._hideControlsNow(), 350);
        }
      });

      // Prevent mouse-clicked control buttons from stealing Space/Enter shortcuts
      this._listen(el.controls, 'click', e => {
        if (e.detail > 0) {
          const btn = e.target.closest('button');
          if (btn) {
            queueMicrotask(() => {
              btn.blur();
              el.root.focus({ preventScroll: true });
            });
          }
        }
      }, { capture: true });

      // Playback buttons
      this._listen(el.btnPlay, 'click', e => { e.stopPropagation(); this.togglePlay(); });
      this._listen(el.btnPrev, 'click', e => { e.stopPropagation(); this._triggerPrev(); });
      this._listen(el.btnNext, 'click', e => { e.stopPropagation(); this._triggerNext(false); });
      this._listen(el.btnPip, 'click', e => { e.stopPropagation(); this.togglePip(); });
      this._listen(el.btnWide, 'click', e => { e.stopPropagation(); this.setWidescreen(!this.state.widescreen); });
      this._listen(el.btnWeb, 'click', e => { e.stopPropagation(); this.setWebFullscreen(!this.state.webFullscreen); });
      this._listen(el.btnFull, 'click', e => { e.stopPropagation(); this.toggleFullscreen(); });

      // Editable time input
      this._listen(el.timeBox, 'click', e => {
        e.stopPropagation();
        if (!this.state.editingTime) this._openTimeEditor();
      });
      this._listen(el.timeInput, 'keydown', e => {
        e.stopPropagation();
        if (e.key === 'Enter') {
          const parsed = parseTimeInput(el.timeInput.value);
          this._closeTimeEditor();
          if (parsed !== null) {
            this.seek(parsed);
            this._flashHint(`已跳转至 ${formatTime(parsed)}`);
          }
        } else if (e.key === 'Escape') {
          this._closeTimeEditor();
        }
      });
      this._listen(el.timeInput, 'blur', () => this._closeTimeEditor());

      // Hover popups (chapter, rate, volume, setting) with anti-flicker delay + touch fallback
      const ctrlItems = el.root.querySelectorAll('.mp-ctrl-item');
      ctrlItems.forEach(item => {
        const name = item.dataset.popup;
        const onEnter = e => {
          if (e.pointerType !== 'mouse') return;
          clearTimeout(this._popupTimer);
          this._openPopup(name);
        };
        this._listen(item, 'pointerenter', onEnter);
        const trigger = item.firstElementChild;
        if (trigger) this._listen(trigger, 'pointerenter', onEnter);
        this._listen(item, 'pointerleave', e => {
          if (e.pointerType !== 'mouse') return;
          if (this.state.draggingVolume && name === 'volume') return;
          clearTimeout(this._popupTimer);
          this._popupTimer = setTimeout(() => {
            if (this.state.hoverPopup === name) this._closePopup();
          }, 150);
        });
      });

      // Instant native-Bilibili button tooltips ([data-tip])
      el.controls.querySelectorAll('[data-tip]').forEach(target => {
        this._listen(target, 'pointerenter', e => {
          if (e.pointerType !== 'mouse' || target.disabled || this.state.editingTime) return;
          this._showTooltip(target);
        });
        this._listen(target, 'pointerleave', () => this._hideTooltip());
        this._listen(target, 'click', () => this._hideTooltip());
      });

      this._listen(el.btnVol, 'click', e => {
        e.stopPropagation();
        const nextMuted = !v.muted;
        if (!nextMuted && v.volume === 0) v.volume = 0.5;
        this.setMuted(nextMuted);
        this._flashHint(v.muted ? '已静音' : `音量 ${Math.round(v.volume * 100)}%`, v.muted ? SVG.volumeOff : SVG.volume);
      });
      this._listen(el.volCtrl, 'wheel', e => {
        e.preventDefault();
        e.stopPropagation();
        const delta = e.deltaY < 0 ? 0.05 : -0.05;
        this.setVolume(clamp(v.volume + delta, 0, 1));
      }, { passive: false });
      this._listen(el.rateLabel, 'click', e => {
        e.stopPropagation();
        this._togglePopupOnTap('rate');
      });
      this._listen(el.vpTrigger, 'click', e => {
        e.stopPropagation();
        this._togglePopupOnTap('viewpoint');
      });
      this._listen(el.btnSetting, 'click', e => {
        e.stopPropagation();
        this._togglePopupOnTap('setting');
      });

      // Rate selection
      this._listen(el.rateList, 'click', e => {
        const li = e.target.closest('.mp-rate-item');
        if (!li) return;
        e.stopPropagation();
        this.setRate(Number(li.dataset.rate));
        this._closePopup();
      });

      // Chapter dropdown selection
      this._listen(el.vpList, 'click', e => {
        const li = e.target.closest('.mp-vp-item');
        if (!li) return;
        e.stopPropagation();
        const t = Number(li.dataset.time);
        if (Number.isFinite(t)) {
          this.seek(t);
          if (v.paused) this.play();
          this._closePopup();
        }
      });

      // Volume vertical slider
      this._bindVolumeSlider();

      // Settings two-level panel
      this._bindSettingPanel();

      // Progress bar hover + drag + 3-tier preview
      this._bindProgressBar();

      // Shadow preview video events
      this._listen(el.previewVideo, 'loadedmetadata', () => {
        this._syncPreviewAspect();
        this._flushPreviewSeek();
      });
      this._listen(el.previewVideo, 'seeked', () => {
        clearTimeout(this._pvWatchdog);
        this._pvSeeking = false;
        this._pvLastDecoded = el.previewVideo.currentTime;
        if (this._pvPendingTime !== null && Math.abs(this._pvPendingTime - this._pvLastDecoded) >= 0.2) {
          this._flushPreviewSeek();
        }
      });
      this._listen(el.previewVideo, 'error', () => {
        clearTimeout(this._pvWatchdog);
        this._pvSeeking = false;
        el.previewMedia.hidden = true;
      });

      // Right-click context menu
      this._listen(el.stage, 'contextmenu', e => {
        if (e.target.closest('.mp-dialog') || e.target.closest('.mp-time-input')) return;
        e.preventDefault();
        e.stopPropagation();
        this._openContextMenu(e.clientX, e.clientY);
      });
      this._listen(document, 'pointerdown', e => {
        if (!el.ctxMenu.contains(e.target)) this._closeContextMenu();
        if (this.state.hoverPopup && !el.root.contains(e.target)) this._closePopup();
      });

      // Dialog close buttons
      el.root.querySelectorAll('.mp-dialog-close').forEach(btn => {
        this._listen(btn, 'click', e => {
          e.stopPropagation();
          const dlg = btn.closest('.mp-dialog');
          if (dlg) dlg.hidden = true;
          if (dlg === el.statsDialog) this._stopStatsLoop();
        });
      });

      // Native fullscreen sync
      const onFs = () => {
        const isFs = getFullscreenEl() === el.root || getFullscreenEl() === el.stage;
        this.state.fullscreen = isFs;
        if (isFs && this.state.webFullscreen) {
          this.state.webFullscreen = false;
          this._emit('webfullscreenchange', false);
        }
        this._syncScreenAttr();
        this._emit('fullscreenchange', isFs);
      };
      this._listen(document, 'fullscreenchange', onFs);
      this._listen(document, 'webkitfullscreenchange', onFs);

      // Keyboard shortcuts (including long-press ArrowRight speed boost)
      this._listen(document, 'keydown', e => this._onKeyDown(e));
      this._listen(document, 'keyup', e => this._onKeyUp(e));
      this._listen(window, 'blur', () => this._endLongPress());
      this._listen(window, 'pagehide', () => this._maybeSavePosition(true));
    }

    _isUiTarget(target) {
      return Boolean(
        target.closest('.mp-controls') ||
        target.closest('.mp-contextmenu') ||
        target.closest('.mp-dialog') ||
        target.closest('.mp-toast-stack') ||
        target.closest('.mp-pause-mark')
      );
    }

    /* ── Progress Bar & 3-Tier Preview ────────────────────────────────────── */
    _bindProgressBar() {
      const wrap = this.el.progressWrap;

      const ratioFromEvent = e => {
        const rect = this.el.progressTrack.getBoundingClientRect();
        if (!rect.width) return 0;
        return clamp((e.clientX - rect.left) / rect.width, 0, 1);
      };

      const updateHoverAt = e => {
        const dur = this.getDuration();
        const r = ratioFromEvent(e);
        const rect = this.el.progressTrack.getBoundingClientRect();
        const x = r * rect.width;
        const time = dur > 0 ? r * dur : 0;

        this.el.indicator.style.left = `${r * 100}%`;
        this._highlightHoveredSegment(time);
        this._updatePreviewPopup(time, x, rect.width);

        if (this.state.draggingProgress && dur > 0) {
          this._renderProgressBars(time, dur);
          this.el.timeCur.textContent = formatTime(time);
          this._syncActiveChapter(time);
        }
      };

      this._listen(wrap, 'pointerenter', e => {
        this._hideTooltip();
        if (this.state.hoverPopup) this._closePopup();
        updateHoverAt(e);
      });
      this._listen(wrap, 'pointermove', e => updateHoverAt(e));

      this._listen(wrap, 'pointerleave', () => {
        if (!this.state.draggingProgress) this._highlightHoveredSegment(-1);
      });

      this._listen(wrap, 'pointerdown', e => {
        if (e.button !== 0) return;
        e.stopPropagation();
        e.preventDefault();
        this.state.draggingProgress = true;
        wrap.classList.add('is-dragging');
        try { wrap.setPointerCapture(e.pointerId); } catch {}
        this._showControls(false);
        updateHoverAt(e);
      });

      const finishDrag = e => {
        if (!this.state.draggingProgress) return;
        this.state.draggingProgress = false;
        wrap.classList.remove('is-dragging');
        try { wrap.releasePointerCapture(e.pointerId); } catch {}
        const dur = this.getDuration();
        if (dur > 0) {
          const t = ratioFromEvent(e) * dur;
          this.seek(t);
        }
        this._highlightHoveredSegment(-1);
        this._scheduleHideControls();
      };

      this._listen(wrap, 'pointerup', finishDrag);
      this._listen(wrap, 'pointercancel', finishDrag);
    }

    _resolvePreviewMode() {
      const pref = this.state.preview;
      if (pref === 'none') return 'none';
      const hasSprite = Boolean(this.state.sprites && this.state.sprites.url && (this.state.sprites.count || 0) > 0);
      if (pref === 'sprite') return hasSprite ? 'sprite' : 'none';
      if (hasSprite) return 'sprite';
      const src = this.state.src;
      const canVideo = Boolean(src && !this._mediaCleanup && !/^blob:/i.test(src));
      if (pref === 'video') return src ? 'video' : 'none';
      return canVideo ? 'video' : 'none';
    }

    _syncPreviewAspect() {
      const mode = this._resolvePreviewMode();
      let ratio = 16 / 9;
      const v = this.el.video;
      const sp = this.state.sprites;
      if (mode === 'sprite' && sp && sp.width && sp.height) {
        ratio = sp.width / sp.height;
      } else if (v.videoWidth && v.videoHeight) {
        ratio = v.videoWidth / v.videoHeight;
      } else if (this.el.previewVideo.videoWidth && this.el.previewVideo.videoHeight) {
        ratio = this.el.previewVideo.videoWidth / this.el.previewVideo.videoHeight;
      }
      ratio = clamp(ratio, 0.75, 2.4);
      const w = 160;
      const h = Math.round(clamp(w / ratio, 72, 136));
      this.el.previewMedia.style.width = `${w}px`;
      this.el.previewMedia.style.height = `${h}px`;
    }

    _updatePreviewPopup(time, x, trackWidth) {
      const { previewPopup, previewCard, previewMedia, previewSprite, previewVideo, previewChapter, previewTime, previewTimeFallback } = this.el;
      const dur = this.getDuration();
      const mode = this._resolvePreviewMode();
      const tStr = formatTime(time);

      previewTime.textContent = tStr;
      previewTimeFallback.textContent = tStr;
      const ch = this._findChapterAt(time);
      previewChapter.textContent = ch ? ch.title : '';

      if (mode === 'sprite' && dur > 0) {
        const sp = this.state.sprites;
        const count = Math.max(1, Number(sp.count) || 1);
        const cols = Math.max(1, Number(sp.cols) || count);
        const rows = Math.max(1, Number(sp.rows) || Math.ceil(count / cols));
        let idx = 0;
        if (Array.isArray(sp.timestamps) && sp.timestamps.length) {
          idx = 0;
          for (let i = 0; i < sp.timestamps.length; i++) {
            if (time >= sp.timestamps[i]) idx = i; else break;
          }
          idx = clamp(idx, 0, count - 1);
        } else {
          idx = clamp(Math.floor((time / dur) * count), 0, count - 1);
        }
        const col = idx % cols;
        const row = Math.floor(idx / cols);
        const px = cols > 1 ? (col / (cols - 1)) * 100 : 0;
        const py = rows > 1 ? (row / (rows - 1)) * 100 : 0;

        previewCard.classList.remove('is-text-only');
        previewMedia.hidden = false;
        previewSprite.hidden = false;
        previewVideo.hidden = true;
        previewTimeFallback.hidden = true;
        if (previewSprite.dataset.url !== sp.url) {
          previewSprite.dataset.url = sp.url;
          previewSprite.style.backgroundImage = cssUrl(sp.url);
        }
        previewSprite.style.backgroundSize = `${cols * 100}% ${rows * 100}%`;
        previewSprite.style.backgroundPosition = `${px}% ${py}%`;
      } else if (mode === 'video' && dur > 0) {
        previewCard.classList.remove('is-text-only');
        previewMedia.hidden = false;
        previewSprite.hidden = true;
        previewVideo.hidden = false;
        previewTimeFallback.hidden = true;
        if (this._pvLoadedSrc !== this.state.src) {
          this._pvLoadedSrc = this.state.src;
          this._pvSeeking = false;
          this._pvLastDecoded = -999;
          previewVideo.src = this.state.src;
          previewVideo.load();
        }
        if (Math.abs(time - this._pvLastDecoded) >= 0.25) {
          this._pvPendingTime = clamp(time, 0, Math.max(0, dur - 0.05));
          this._flushPreviewSeek();
        }
      } else {
        previewCard.classList.add('is-text-only');
        previewMedia.hidden = true;
        previewTimeFallback.hidden = false;
      }

      const halfW = (previewPopup.offsetWidth || (mode === 'none' ? 56 : 162)) / 2;
      const clampedX = clamp(x, halfW, Math.max(halfW, trackWidth - halfW));
      previewPopup.style.left = `${clampedX}px`;
    }

    _flushPreviewSeek() {
      const pv = this.el.previewVideo;
      if (this._pvSeeking || this._pvPendingTime === null || pv.readyState < 1) return;
      const target = this._pvPendingTime;
      this._pvPendingTime = null;
      if (Math.abs(target - pv.currentTime) < 0.15 && this._pvLastDecoded >= 0) return;

      this._pvSeeking = true;
      clearTimeout(this._pvWatchdog);
      this._pvWatchdog = setTimeout(() => {
        this._pvSeeking = false;
        if (this._pvPendingTime !== null) this._flushPreviewSeek();
      }, 650);

      try {
        const dur = this.getDuration();
        if (typeof pv.fastSeek === 'function' && dur >= 300) pv.fastSeek(target);
        else pv.currentTime = target;
      } catch {
        this._pvSeeking = false;
      }
    }

    _resetPreviewVideo() {
      clearTimeout(this._pvWatchdog);
      this._pvLoadedSrc = '';
      this._pvSeeking = false;
      this._pvPendingTime = null;
      this._pvLastDecoded = -999;
      const pv = this.el.previewVideo;
      pv.pause();
      pv.removeAttribute('src');
      try { pv.load(); } catch {}
    }

    /* ── Volume & Settings Panel ──────────────────────────────────────────── */
    _bindVolumeSlider() {
      const slider = this.el.volSlider;
      const applyFromEvent = e => {
        const rect = this.el.volTrack.getBoundingClientRect();
        if (!rect.height) return;
        const val = clamp(1 - (e.clientY - rect.top) / rect.height, 0, 1);
        this.setVolume(val);
      };
      this._listen(slider, 'pointerdown', e => {
        e.stopPropagation();
        e.preventDefault();
        this.state.draggingVolume = true;
        try { slider.setPointerCapture(e.pointerId); } catch {}
        applyFromEvent(e);
      });
      this._listen(slider, 'pointermove', e => {
        if (this.state.draggingVolume) applyFromEvent(e);
      });
      const done = e => {
        if (!this.state.draggingVolume) return;
        this.state.draggingVolume = false;
        try { slider.releasePointerCapture(e.pointerId); } catch {}
        const rect = this.el.volCtrl.getBoundingClientRect();
        const popRect = this.el.volCtrl.querySelector('.mp-volume-popup').getBoundingClientRect();
        const inside = (e.clientX >= rect.left && e.clientX <= rect.right && e.clientY >= rect.top && e.clientY <= rect.bottom) ||
                       (e.clientX >= popRect.left && e.clientX <= popRect.right && e.clientY >= popRect.top && e.clientY <= popRect.bottom);
        if (!inside && this.state.hoverPopup === 'volume') this._closePopup();
      };
      this._listen(slider, 'pointerup', done);
      this._listen(slider, 'pointercancel', done);
    }

    _bindSettingPanel() {
      const popup = this.el.settingPopup;

      this._listen(popup, 'click', e => {
        e.stopPropagation();
        const sw = e.target.closest('.mp-setting-row[data-setting]');
        if (sw) {
          const key = sw.dataset.setting;
          if (key === 'mirror') this.setMirror(!this.state.mirror);
          else if (key === 'loop') this._setPlayMode(this.state.playMode === 'loop' ? 'next' : 'loop');
          else if (key === 'autonext') this._setPlayMode(this.state.playMode === 'next' ? 'pause' : 'next');
          return;
        }
        if (e.target.closest('.mp-setting-more-btn')) {
          this._setSettingPage('more');
          return;
        }
        if (e.target.closest('.mp-setting-back')) {
          this._setSettingPage('main');
          return;
        }
        const rb = e.target.closest('.mp-radio-btn');
        if (rb) {
          const grp = rb.closest('.mp-radio-grid')?.dataset.group;
          const val = rb.dataset.val;
          if (grp === 'playMode') this._setPlayMode(val);
          else if (grp === 'aspect') this.setAspect(val);
          else if (grp === 'longPressRate') {
            this.state.longPressRate = Number(val) || 3;
            this._syncSettingUi();
            this._savePrefs();
          }
          return;
        }
        const ck = e.target.closest('.mp-check-item[data-check]');
        if (ck && ck.dataset.check === 'lightsOff') {
          this.setLightsOff(!this.state.lightsOff);
        }
      });

      this._listen(popup, 'keydown', e => {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        const t = e.target.closest('[role="switch"], [role="checkbox"]');
        if (t) {
          e.preventDefault();
          e.stopPropagation();
          t.click();
        }
      });
    }

    _setSettingPage(page) {
      this.state.settingPage = page;
      const popup = this.el.settingPopup;
      popup.dataset.page = page;
      const activePage = page === 'more' ? this.el.settingMore : this.el.settingMain;
      const w = page === 'more' ? 268 : 146;
      const h = activePage.offsetHeight || (page === 'more' ? 250 : 140);
      popup.style.width = `${w}px`;
      popup.style.height = `${h}px`;
    }

    _syncSettingUi() {
      const p = this.el.settingPopup;
      const setSw = (k, on) => {
        const node = p.querySelector(`[data-setting="${k}"]`);
        if (node) node.setAttribute('aria-checked', on ? 'true' : 'false');
      };
      setSw('mirror', this.state.mirror);
      setSw('loop', this.state.playMode === 'loop');
      setSw('autonext', this.state.playMode === 'next');

      const syncGroup = (g, cur) => {
        p.querySelectorAll(`[data-group="${g}"] .mp-radio-btn`).forEach(btn => {
          btn.classList.toggle('is-active', btn.dataset.val === String(cur));
        });
      };
      syncGroup('playMode', this.state.playMode);
      syncGroup('aspect', this.state.aspect);
      syncGroup('longPressRate', this.state.longPressRate);

      const ck = p.querySelector('[data-check="lightsOff"]');
      if (ck) ck.setAttribute('aria-checked', this.state.lightsOff ? 'true' : 'false');
    }

    /* ── Chapters & Segmented Progress Bar ────────────────────────────────── */
    _renderSegments() {
      const dur = this.getDuration();
      const chs = this.state.chapters;
      const segs = [];

      if (dur > 0 && chs.length >= 2) {
        const clean = chs
          .map((c, i) => ({ t: clamp(Number(c.t) || 0, 0, dur), title: String(c.title || `第 ${i + 1} 节`).trim() }))
          .filter(c => c.t < dur - 0.25)
          .sort((a, b) => a.t - b.t);

        if (clean.length >= 2) {
          if (clean[0].t > 0.8) {
            segs.push({ start: 0, end: clean[0].t, title: '', chapterIdx: -1 });
          }
          for (let i = 0; i < clean.length; i++) {
            const start = i === 0 && clean[0].t <= 0.8 ? 0 : clean[i].t;
            const end = i + 1 < clean.length ? clean[i + 1].t : dur;
            if (end > start + 0.05) {
              segs.push({ start, end, title: clean[i].title, chapterIdx: i });
            }
          }
        }
      }

      if (!segs.length) {
        segs.push({ start: 0, end: Math.max(1, dur), title: '', chapterIdx: -1 });
      }

      this.state.segments = segs;
      const total = Math.max(0.001, segs[segs.length - 1].end);
      const frag = document.createDocumentFragment();
      this._segEls = segs.map(seg => {
        const div = document.createElement('div');
        div.className = 'mp-seg';
        div.style.flex = `${Math.max(0.002, (seg.end - seg.start) / total)} 0 0%`;
        div.innerHTML = '<div class="mp-seg-buf"></div><div class="mp-seg-cur"></div>';
        frag.appendChild(div);
        return {
          el: div,
          buf: div.firstElementChild,
          cur: div.lastElementChild,
          start: seg.start,
          end: seg.end
        };
      });
      this.el.progressTrack.innerHTML = '';
      this.el.progressTrack.appendChild(frag);
      this._updateTimeUi();
      this._updateBufferedUi();
      this._renderChapterMenu();
    }

    _renderChapterMenu() {
      const chs = this.state.chapters;
      const show = chs.length >= 2;
      this.el.viewpoint.hidden = !show;
      if (!show) {
        this.el.vpList.innerHTML = '';
        return;
      }
      this.el.vpList.innerHTML = chs.map((c, idx) =>
        `<li class="mp-vp-item" data-idx="${idx}" data-time="${c.t}">
          <span class="mp-vp-item-title">${esc(c.title)}</span>
          <span class="mp-vp-item-time">${formatTime(c.t)}</span>
        </li>`
      ).join('');
      this._syncActiveChapter(this.getCurrentTime(), true);
    }

    _findChapterAt(sec) {
      const chs = this.state.chapters;
      if (chs.length < 2) return null;
      let hit = null;
      for (let i = 0; i < chs.length; i++) {
        if (sec + 0.15 >= chs[i].t) hit = { ...chs[i], idx: i };
        else break;
      }
      return hit;
    }

    _syncActiveChapter(sec, force = false) {
      const chs = this.state.chapters;
      if (chs.length < 2) return;
      const hit = this._findChapterAt(sec);
      const nextIdx = hit ? hit.idx : 0;
      if (!force && nextIdx === this.state.activeChapterIdx) return;
      this.state.activeChapterIdx = nextIdx;
      const active = chs[nextIdx] || chs[0];
      this.el.vpName.textContent = active ? active.title : '';
      this.el.vpList.querySelectorAll('.mp-vp-item').forEach(li => {
        li.classList.toggle('is-active', Number(li.dataset.idx) === nextIdx);
      });
      this._emit('chapterchange', { index: nextIdx, chapter: active });
    }

    _highlightHoveredSegment(sec) {
      if (!this._segEls) return;
      const hasMulti = this._segEls.length > 1;
      for (const s of this._segEls) {
        const hit = hasMulti && sec >= 0 && sec >= s.start && sec <= s.end;
        s.el.classList.toggle('is-hover', hit);
      }
    }

    _renderProgressBars(cur, dur) {
      const pct = dur > 0 ? clamp(cur / dur, 0, 1) : 0;
      this.el.progressThumb.style.left = `${pct * 100}%`;
      this.el.shadowCur.style.transform = `scaleX(${pct})`;
      if (!this._segEls) return;
      for (const s of this._segEls) {
        const span = Math.max(0.001, s.end - s.start);
        const r = dur > 0 ? clamp((cur - s.start) / span, 0, 1) : 0;
        s.cur.style.transform = `scaleX(${r})`;
      }
    }

    _updateBufferedUi() {
      const v = this.el.video;
      const dur = this.getDuration();
      let bufEnd = 0;
      try {
        if (dur > 0 && v.buffered.length) {
          for (let i = 0; i < v.buffered.length; i++) {
            if (v.buffered.start(i) <= v.currentTime + 1 && v.buffered.end(i) > bufEnd) {
              bufEnd = v.buffered.end(i);
            }
          }
          if (!bufEnd) bufEnd = v.buffered.end(v.buffered.length - 1);
        }
      } catch {}
      const pct = dur > 0 ? clamp(bufEnd / dur, 0, 1) : 0;
      this.el.shadowBuf.style.transform = `scaleX(${pct})`;
      if (!this._segEls) return;
      for (const s of this._segEls) {
        const span = Math.max(0.001, s.end - s.start);
        const r = dur > 0 ? clamp((bufEnd - s.start) / span, 0, 1) : 0;
        s.buf.style.transform = `scaleX(${r})`;
      }
    }

    _updateTimeUi() {
      const cur = this.getCurrentTime();
      const dur = this.getDuration();
      this.el.timeCur.textContent = formatTime(cur);
      this.el.timeDur.textContent = formatTime(dur);
      this._renderProgressBars(cur, dur);
      this._syncActiveChapter(cur);
    }

    /* ── Popups, Time Edit, Controls Visibility ───────────────────────────── */
    _showTooltip(target) {
      const tip = target.dataset.tip;
      if (!tip) return;
      if (this.state.hoverPopup) this._closePopup();
      const tt = this.el.tooltip;
      tt.textContent = tip;
      tt.classList.add('is-open');
      const ctrlRect = this.el.controls.getBoundingClientRect();
      const btnRect = target.getBoundingClientRect();
      const center = btnRect.left - ctrlRect.left + btnRect.width / 2;
      const half = (tt.offsetWidth || 64) / 2;
      const clamped = clamp(center, half + 8, Math.max(half + 8, ctrlRect.width - half - 8));
      tt.style.left = `${clamped}px`;
    }

    _hideTooltip() {
      this.el.tooltip.classList.remove('is-open');
    }

    _openPopup(name) {
      clearTimeout(this._popupTimer);
      this._hideTooltip();
      if (this.state.hoverPopup === name) return;
      this._closePopup();
      const node = this.el.root.querySelector(`.mp-ctrl-item[data-popup="${name}"]`);
      if (!node || node.hidden) return;
      node.classList.add('is-open');
      this.state.hoverPopup = name;
      if (name === 'setting') this._setSettingPage('main');
      if (name === 'viewpoint') {
        const act = this.el.vpList.querySelector('.is-active');
        if (act) act.scrollIntoView({ block: 'nearest' });
      }
    }

    _closePopup() {
      clearTimeout(this._popupTimer);
      if (!this.state.hoverPopup) return;
      this.el.root.querySelectorAll('.mp-ctrl-item.is-open').forEach(n => n.classList.remove('is-open'));
      this.state.hoverPopup = null;
    }

    _togglePopupOnTap(name) {
      if (this.state.hoverPopup === name) this._closePopup();
      else this._openPopup(name);
    }

    _openTimeEditor() {
      this.state.editingTime = true;
      this.el.timeLabel.hidden = true;
      this.el.timeInput.hidden = false;
      this.el.timeInput.value = formatTime(this.getCurrentTime());
      this.el.timeInput.focus();
      this.el.timeInput.select();
      this._showControls(false);
    }

    _closeTimeEditor() {
      if (!this.state.editingTime) return;
      this.state.editingTime = false;
      this.el.timeInput.hidden = true;
      this.el.timeLabel.hidden = false;
      this.el.root.focus({ preventScroll: true });
      this._scheduleHideControls();
    }

    _showControls(autoHide = true) {
      clearTimeout(this._hideTimer);
      this.el.root.dataset.ctrlHidden = 'false';
      if (autoHide) this._scheduleHideControls();
    }

    _scheduleHideControls() {
      clearTimeout(this._hideTimer);
      if (this.el.video.paused || this.state.draggingProgress || this.state.editingTime) return;
      this._hideTimer = setTimeout(() => this._hideControlsNow(), 2800);
    }

    _hideControlsNow() {
      if (this.el.video.paused || this.state.draggingProgress || this.state.editingTime || this.state.hoverPopup) return;
      if (this.el.ctxMenu.classList.contains('is-open')) return;
      this.el.root.dataset.ctrlHidden = 'true';
    }

    /* ── Context Menu, Stats & Toasts ─────────────────────────────────────── */
    _openContextMenu(clientX, clientY) {
      this._closePopup();
      const items = [
        { id: 'mirror', label: '镜像画面', active: this.state.mirror },
        { id: 'loop', label: '单集循环', active: this.state.playMode === 'loop' },
        { id: 'lights', label: '关灯模式', active: this.state.lightsOff },
        ...(this.opts.allowSkinSwitch ? [{
          id: 'skin',
          label: this.state.skin === 'metro' ? '切换 B 站经典皮肤' : '切换 Metro 直角皮肤'
        }] : []),
        { id: 'copyTime', label: `复制当前时间点 (${formatTime(this.getCurrentTime())})` },
        { id: 'hotkeys', label: '快捷键说明' },
        { id: 'stats', label: '视频统计信息' }
      ];

      const menu = this.el.ctxMenu;
      menu.innerHTML = items.map(it =>
        `<li data-act="${it.id}" class="${it.active ? 'is-active' : ''}"><span>${esc(it.label)}</span>${it.active ? '<span class="mp-ctx-mark">✓</span>' : ''}</li>`
      ).join('');

      menu.classList.add('is-open');
      const stageRect = this.el.stage.getBoundingClientRect();
      const mw = menu.offsetWidth || 168;
      const mh = menu.offsetHeight || 220;
      const x = clamp(clientX - stageRect.left, 6, Math.max(6, stageRect.width - mw - 6));
      const y = clamp(clientY - stageRect.top, 6, Math.max(6, stageRect.height - mh - 6));
      menu.style.left = `${x}px`;
      menu.style.top = `${y}px`;

      menu.onclick = ev => {
        const li = ev.target.closest('li[data-act]');
        if (!li) return;
        ev.stopPropagation();
        const act = li.dataset.act;
        this._closeContextMenu();
        if (act === 'mirror') this.setMirror(!this.state.mirror);
        else if (act === 'loop') this._setPlayMode(this.state.playMode === 'loop' ? 'next' : 'loop');
        else if (act === 'lights') this.setLightsOff(!this.state.lightsOff);
        else if (act === 'skin') this.setSkin(this.state.skin === 'metro' ? 'bilibili' : 'metro');
        else if (act === 'copyTime') this._copyCurrentTime();
        else if (act === 'hotkeys') {
          this.el.statsDialog.hidden = true;
          this._stopStatsLoop();
          this.el.hotkeysDialog.hidden = false;
        } else if (act === 'stats') {
          this.el.hotkeysDialog.hidden = true;
          this._openStatsDialog();
        }
      };
    }

    _closeContextMenu() {
      this.el.ctxMenu.classList.remove('is-open');
    }

    _copyCurrentTime() {
      const text = formatTime(this.getCurrentTime());
      const done = () => this.showToast(`已复制时间点 ${text}`, { duration: 2500 });
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done).catch(() => {
          this._fallbackCopy(text);
          done();
        });
      } else {
        this._fallbackCopy(text);
        done();
      }
    }

    _fallbackCopy(text) {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.style.cssText = 'position:fixed;opacity:0;pointer-events:none';
      document.body.appendChild(ta);
      ta.select();
      try { document.execCommand('copy'); } catch {}
      ta.remove();
    }

    _openStatsDialog() {
      this.el.statsDialog.hidden = false;
      const render = () => {
        const v = this.el.video;
        const q = typeof v.getVideoPlaybackQuality === 'function' ? v.getVideoPlaybackQuality() : null;
        let buf = 0;
        try {
          for (let i = 0; i < v.buffered.length; i++) {
            if (v.buffered.start(i) <= v.currentTime + 0.5 && v.buffered.end(i) > v.currentTime) {
              buf = v.buffered.end(i) - v.currentTime;
            }
          }
        } catch {}
        const pvMode = this._resolvePreviewMode();
        const pvLabel = pvMode === 'sprite' ? 'CSS 雪碧图 (0 CORS)' : pvMode === 'video' ? '影子 <video> 实时解码' : '纯文字气泡';
        const rows = [
          ['播放器内核', this.state.engineLabel],
          ['视觉皮肤', this.state.skin === 'metro' ? 'Metro 直角' : 'Bilibili 经典'],
          ['视频分辨率', v.videoWidth ? `${v.videoWidth} × ${v.videoHeight}` : '未知'],
          ['视图尺寸', `${Math.round(v.clientWidth)} × ${Math.round(v.clientHeight)}`],
          ['播放进度', `${formatTime(v.currentTime)} / ${formatTime(v.duration)}`],
          ['播放倍速', `${v.playbackRate.toFixed(2)}x`],
          ['前置缓冲', `${buf.toFixed(1)} s`],
          ['解码 / 掉帧', q ? `${q.totalVideoFrames} / ${q.droppedVideoFrames}` : '浏览器未提供'],
          ['进度预览', pvLabel],
          ['音量', v.muted ? '静音' : `${Math.round(v.volume * 100)}%`]
        ];
        this.el.statsBody.innerHTML = rows.map(([k, val]) =>
          `<div class="mp-stat-row"><span class="mp-stat-k">${esc(k)}</span><span class="mp-stat-v">${esc(val)}</span></div>`
        ).join('');
      };
      render();
      this._stopStatsLoop();
      this._statsTimer = setInterval(render, 500);
    }

    _stopStatsLoop() {
      clearInterval(this._statsTimer);
      this._statsTimer = 0;
    }

    showToast(text, opts = {}) {
      const { actionText = '', onAction = null, duration = 5000 } = opts;
      const item = document.createElement('div');
      item.className = 'mp-toast-item';
      item.innerHTML = `
        <button class="mp-toast-close" type="button" title="关闭">${SVG.close}</button>
        <span class="mp-toast-text">${esc(text)}</span>
        ${actionText ? `<button class="mp-toast-action" type="button">${esc(actionText)}</button>` : ''}
      `;

      const remove = () => {
        if (!item.parentNode) return;
        item.classList.remove('is-show');
        setTimeout(() => item.remove(), 220);
      };

      item.querySelector('.mp-toast-close').addEventListener('click', e => {
        e.stopPropagation();
        remove();
      });
      const actBtn = item.querySelector('.mp-toast-action');
      if (actBtn) {
        actBtn.addEventListener('click', e => {
          e.stopPropagation();
          if (typeof onAction === 'function') onAction();
          remove();
        });
      }

      // Cap stack at 3 visible toasts
      while (this.el.toastStack.children.length >= 3) {
        this.el.toastStack.firstElementChild.remove();
      }
      this.el.toastStack.appendChild(item);
      requestAnimationFrame(() => item.classList.add('is-show'));
      if (duration > 0) setTimeout(remove, duration);
      return remove;
    }

    _flashHint(text, iconSvg = '') {
      clearTimeout(this._hintTimer);
      this.el.centerHint.innerHTML = `${iconSvg}<span>${esc(text)}</span>`;
      this.el.centerHint.classList.add('is-show');
      this._hintTimer = setTimeout(() => {
        this.el.centerHint.classList.remove('is-show');
      }, 900);
    }

    /* ── Keyboard Shortcuts & Long-Press → Speed Boost ────────────────────── */
    _hotkeysActive() {
      if (this._destroyed) return false;
      const ae = document.activeElement;
      if (isTypingTarget(ae)) return false;
      if (this.state.fullscreen || this.state.webFullscreen) return true;
      if (this.el.root.contains(ae)) return true;
      if (!this.opts.globalHotkeys) return false;
      // Only handle global shortcuts when player is visible in layout
      const rect = this.el.root.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0;
    }

    _onKeyDown(e) {
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      if (!this._hotkeysActive()) return;

      const key = e.key;
      if (key === 'Escape') {
        if (this.el.ctxMenu.classList.contains('is-open')) {
          this._closeContextMenu();
        } else if (!this.el.statsDialog.hidden || !this.el.hotkeysDialog.hidden) {
          this.el.statsDialog.hidden = true;
          this.el.hotkeysDialog.hidden = true;
          this._stopStatsLoop();
        } else if (this.state.webFullscreen) {
          this.setWebFullscreen(false);
        } else if (this.state.lightsOff) {
          this.setLightsOff(false);
        }
        return;
      }

      if (key === ' ' || key === 'k' || key === 'K') {
        e.preventDefault();
        this.togglePlay();
      } else if (key === 'ArrowLeft') {
        e.preventDefault();
        this.seek(this.getCurrentTime() - this.opts.seekStep);
        this._flashHint(`-${this.opts.seekStep}s`);
      } else if (key === 'ArrowRight') {
        e.preventDefault();
        if (e.repeat || this._longPressActive || this._longPressTimer) return;
        this._longPressTimer = setTimeout(() => {
          this._longPressTimer = 0;
          this._startLongPress();
        }, 250);
      } else if (key === 'ArrowUp') {
        e.preventDefault();
        this.setVolume(clamp(this.el.video.volume + 0.1, 0, 1));
        this._flashHint(`音量 ${Math.round(this.el.video.volume * 100)}%`, SVG.volume);
      } else if (key === 'ArrowDown') {
        e.preventDefault();
        this.setVolume(clamp(this.el.video.volume - 0.1, 0, 1));
        this._flashHint(`音量 ${Math.round(this.el.video.volume * 100)}%`, this.el.video.volume === 0 ? SVG.volumeOff : SVG.volume);
      } else if (key === 'm' || key === 'M') {
        e.preventDefault();
        this.setMuted(!this.el.video.muted);
        this._flashHint(this.el.video.muted ? '已静音' : `音量 ${Math.round(this.el.video.volume * 100)}%`, this.el.video.muted ? SVG.volumeOff : SVG.volume);
      } else if (key === '[') {
        e.preventDefault();
        this._triggerPrev();
      } else if (key === ']') {
        e.preventDefault();
        this._triggerNext(false);
      } else if ((key === 't' || key === 'T') && this.opts.showWidescreen) {
        e.preventDefault();
        this.setWidescreen(!this.state.widescreen);
      } else if ((key === 'w' || key === 'W') && this.opts.showWebFullscreen) {
        e.preventDefault();
        this.setWebFullscreen(!this.state.webFullscreen);
      } else if (key === 'f' || key === 'F') {
        e.preventDefault();
        this.toggleFullscreen();
      }
    }

    _onKeyUp(e) {
      if (e.key !== 'ArrowRight') return;
      if (this._longPressTimer) {
        clearTimeout(this._longPressTimer);
        this._longPressTimer = 0;
        this.seek(this.getCurrentTime() + this.opts.seekStep);
        this._flashHint(`+${this.opts.seekStep}s`);
      } else if (this._longPressActive) {
        this._endLongPress();
      }
    }

    _startLongPress() {
      if (this._longPressActive || this._destroyed) return;
      const v = this.el.video;
      this._longPressActive = true;
      this._savedRateLP = this.state.rate;
      this._wasPausedLP = v.paused;
      const boost = this.state.longPressRate;
      this.el.speedText.textContent = `${boost.toFixed(1)}x 倍速播放中`;
      this.el.root.dataset.longpress = 'true';
      v.playbackRate = boost;
      if (v.paused) {
        const p = v.play();
        if (p && p.catch) p.catch(() => {});
      }
    }

    _endLongPress() {
      if (this._longPressTimer) {
        clearTimeout(this._longPressTimer);
        this._longPressTimer = 0;
      }
      if (!this._longPressActive) return;
      this._longPressActive = false;
      this.el.root.dataset.longpress = 'false';
      this.el.video.playbackRate = this._savedRateLP;
      if (this._wasPausedLP) this.el.video.pause();
    }

    /* ── Resume Position & Prefs Persistence ──────────────────────────────── */
    _savePrefs() {
      if (!this.opts.persistPrefs) return;
      storageWrite(this._prefKey, {
        volume: this.state.volume,
        muted: this.state.muted,
        longPressRate: this.state.longPressRate,
        playMode: this.state.playMode
      });
    }

    _getSavedPosition(key) {
      if (!this.opts.rememberPosition || !key) return 0;
      const map = storageRead(this._posKey, {});
      const val = Number(map[key]);
      return Number.isFinite(val) && val > 5 ? val : 0;
    }

    _maybeSavePosition(force) {
      if (!this.opts.rememberPosition || !this.state.resumeKey) return;
      const now = Date.now();
      if (!force && now - this._lastPosSave < 3000) return;
      const cur = this.getCurrentTime();
      const dur = this.getDuration();
      if (!dur || !Number.isFinite(cur)) return;
      this._lastPosSave = now;
      const map = storageRead(this._posKey, {});
      if (cur < 5 || cur >= dur - 4) {
        delete map[this.state.resumeKey];
      } else {
        map[this.state.resumeKey] = Math.floor(cur);
        const keys = Object.keys(map);
        if (keys.length > 300) {
          keys.slice(0, keys.length - 300).forEach(k => delete map[k]);
        }
      }
      storageWrite(this._posKey, map);
    }

    _clearSavedPosition() {
      if (!this.opts.rememberPosition || !this.state.resumeKey) return;
      const map = storageRead(this._posKey, {});
      if (this.state.resumeKey in map) {
        delete map[this.state.resumeKey];
        storageWrite(this._posKey, map);
      }
    }

    _applyPendingResume() {
      if (this._resumedThisLoad || !this._pendingResumeSec) return;
      const dur = this.getDuration();
      const target = this._pendingResumeSec;
      this._pendingResumeSec = 0;
      this._resumedThisLoad = true;
      if (dur > 0 && target > 5 && target < dur - 4) {
        this.seek(target);
        this.showToast(`已为您定位至 ${formatTime(target)}`, {
          actionText: '从头播放',
          onAction: () => {
            this.seek(0);
            this._clearSavedPosition();
            this.play();
          },
          duration: 6000
        });
      }
    }

    /* ── UI Sync Helpers ──────────────────────────────────────────────────── */
    _syncVolumeUi() {
      const v = this.el.video;
      const eff = v.muted ? 0 : v.volume;
      const pct = Math.round(eff * 100);
      this.el.volNum.textContent = String(pct);
      this.el.volFill.style.height = `${pct}%`;
      this.el.volDot.style.bottom = `${pct}%`;
      this.el.btnVol.innerHTML = pct === 0 ? SVG.volumeOff : SVG.volume;
    }

    _syncRateUi() {
      const r = this.state.rate;
      this.el.rateLabel.textContent = Math.abs(r - 1) < 0.01 ? '倍速' : `${r}x`;
      this.el.rateList.querySelectorAll('.mp-rate-item').forEach(li => {
        li.classList.toggle('is-active', Math.abs(Number(li.dataset.rate) - r) < 0.01);
      });
    }

    _syncNavUi() {
      const showAny = this.state.hasPrev || this.state.hasNext || typeof this.opts.onPrev === 'function' || typeof this.opts.onNext === 'function';
      this.el.btnPrev.hidden = !showAny;
      this.el.btnNext.hidden = !showAny;
      this.el.btnPrev.disabled = !this.state.hasPrev;
      this.el.btnNext.disabled = !this.state.hasNext;
    }

    _syncScreenAttr() {
      const s = this.state.fullscreen ? 'full' : this.state.webFullscreen ? 'web' : this.state.widescreen ? 'wide' : 'normal';
      this.el.root.dataset.screen = s;
      this.el.btnWide.innerHTML = this.state.widescreen ? SVG.wideOff : SVG.wide;
      this.el.btnWide.dataset.tip = this.state.widescreen ? '退出宽屏 (T)' : '宽屏模式 (T)';
      this.el.btnWeb.innerHTML = this.state.webFullscreen ? SVG.webOff : SVG.web;
      this.el.btnWeb.dataset.tip = this.state.webFullscreen ? '退出网页全屏 (W)' : '网页全屏 (W)';
      this.el.btnFull.innerHTML = this.state.fullscreen ? SVG.fullOff : SVG.full;
      this.el.btnFull.dataset.tip = this.state.fullscreen ? '退出全屏 (F)' : '进入全屏 (F)';
    }

    _updateClock() {
      const d = new Date();
      const pad = n => (n < 10 ? '0' + n : '' + n);
      this.el.topClock.textContent = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    }

    _setPlayMode(mode) {
      if (!PLAY_MODES.some(m => m.id === mode)) return;
      this.state.playMode = mode;
      this.el.video.loop = mode === 'loop';
      this._syncSettingUi();
      this._savePrefs();
    }

    _triggerPrev() {
      if (!this.state.hasPrev) return;
      this._maybeSavePosition(true);
      this._emit('prev');
      if (typeof this.opts.onPrev === 'function') this.opts.onPrev(this);
    }

    _triggerNext(auto) {
      if (!this.state.hasNext) return;
      this._maybeSavePosition(true);
      this._emit('next', { auto: Boolean(auto) });
      if (typeof this.opts.onNext === 'function') this.opts.onNext(this, { auto: Boolean(auto) });
    }

    /* ── Public API ───────────────────────────────────────────────────────── */
    load(source) {
      if (this._destroyed) return this;
      const cfg = typeof source === 'string' ? { src: source } : (source || {});
      const nextResumeKey = cfg.resumeKey !== undefined ? cfg.resumeKey : '';
      if (this.state.resumeKey && this.state.resumeKey !== nextResumeKey) {
        this._maybeSavePosition(true);
      }
      this._endLongPress();
      this._resetPreviewVideo();

      if (this._mediaCleanup) {
        try { this._mediaCleanup(); } catch {}
        this._mediaCleanup = null;
      }

      const v = this.el.video;
      v.pause();

      this.state.src = cfg.src || '';
      this.state.durationHint = Number(cfg.duration) > 0 ? Number(cfg.duration) : 0;
      this.state.resumeKey = nextResumeKey;
      this.state.sprites = cfg.sprites !== undefined ? cfg.sprites : null;
      this.state.engineLabel = 'HTML5 Native';
      this._resumedThisLoad = false;
      this._pendingResumeSec = cfg.startTime > 0 ? Number(cfg.startTime) : this._getSavedPosition(this.state.resumeKey);

      if (cfg.title !== undefined) this.setTitle(cfg.title);
      if (cfg.poster !== undefined) v.poster = cfg.poster || '';
      if (cfg.chapters !== undefined) this.setChapters(cfg.chapters);
      else this.setChapters([]);
      if (cfg.hasPrev !== undefined || cfg.hasNext !== undefined) {
        this.setNav({ hasPrev: cfg.hasPrev, hasNext: cfg.hasNext });
      }
      if (cfg.preview !== undefined) this.state.preview = cfg.preview;

      this.el.previewSprite.dataset.url = '';
      this.el.root.dataset.state = 'paused';
      this.el.btnPlay.innerHTML = SVG.play;
      this._renderProgressBars(0, 1);

      const attach = cfg.attachMedia || this.opts.attachMedia;
      if (typeof attach === 'function' && this.state.src) {
        this.state.engineLabel = cfg.engineLabel || 'Custom Media Engine';
        const cleanup = attach(v, this.state.src, this);
        if (typeof cleanup === 'function') this._mediaCleanup = cleanup;
      } else if (this.state.src) {
        v.src = this.state.src;
        v.load();
      } else {
        v.removeAttribute('src');
        v.load();
      }

      v.playbackRate = this.state.rate;
      v.loop = this.state.playMode === 'loop';
      this._syncPreviewAspect();
      this._emit('load', cfg);

      if (cfg.autoplay) this.play();
      return this;
    }

    play() {
      const p = this.el.video.play();
      if (p && typeof p.catch === 'function') p.catch(() => {});
      return p;
    }

    pause() {
      this.el.video.pause();
      return this;
    }

    togglePlay() {
      const v = this.el.video;
      if (v.ended) {
        v.currentTime = 0;
        return this.play();
      }
      return v.paused ? this.play() : this.pause();
    }

    seek(sec) {
      const dur = this.getDuration();
      const target = dur > 0 ? clamp(Number(sec) || 0, 0, dur) : Math.max(0, Number(sec) || 0);
      this.el.video.currentTime = target;
      this._updateTimeUi();
      this._emit('seek', { time: target });
      return this;
    }

    setRate(rate) {
      const r = clamp(Number(rate) || 1, 0.25, 4);
      this.state.rate = r;
      this.el.video.playbackRate = r;
      this._syncRateUi();
      return this;
    }

    setVolume(vol) {
      const v = clamp(Number(vol) || 0, 0, 1);
      this.el.video.volume = v;
      if (v > 0 && this.el.video.muted) this.el.video.muted = false;
      this._syncVolumeUi();
      return this;
    }

    setMuted(muted) {
      this.el.video.muted = Boolean(muted);
      this._syncVolumeUi();
      return this;
    }

    setTitle(title) {
      this.state.title = String(title || '');
      this.el.topTitle.textContent = this.state.title;
      this.el.root.dataset.hasTitle = this.state.title ? 'true' : 'false';
      return this;
    }

    setChapters(chapters) {
      this.state.chapters = Array.isArray(chapters)
        ? chapters
            .map((c, i) => ({ t: Math.max(0, Number(c.t ?? c.time ?? c.from) || 0), title: String(c.title ?? c.content ?? `第 ${i + 1} 节`).trim() }))
            .sort((a, b) => a.t - b.t)
        : [];
      this.state.activeChapterIdx = -1;
      this._renderSegments();
      return this;
    }

    setSprites(sprites) {
      this.state.sprites = sprites || null;
      this.el.previewSprite.dataset.url = '';
      this._syncPreviewAspect();
      return this;
    }

    setNav({ hasPrev, hasNext } = {}) {
      if (hasPrev !== undefined) this.state.hasPrev = Boolean(hasPrev);
      if (hasNext !== undefined) this.state.hasNext = Boolean(hasNext);
      this._syncNavUi();
      return this;
    }

    setSkin(skin) {
      const next = skin === 'bilibili' ? 'bilibili' : 'metro';
      this.state.skin = next;
      this.el.root.dataset.skin = next;
      this._emit('skinchange', next);
      return this;
    }

    setAspect(aspect, silent = false) {
      const next = ASPECTS.some(a => a.id === aspect) ? aspect : 'auto';
      this.state.aspect = next;
      this.el.root.dataset.aspect = next;
      this._syncSettingUi();
      if (!silent) this._flashHint(`视频比例：${ASPECTS.find(a => a.id === next).label}`);
      return this;
    }

    setMirror(on, silent = false) {
      this.state.mirror = Boolean(on);
      this.el.root.dataset.mirror = this.state.mirror ? 'true' : 'false';
      this._syncSettingUi();
      if (!silent) this._flashHint(this.state.mirror ? '已开启镜像' : '已关闭镜像');
      return this;
    }

    setLoop(on) {
      this._setPlayMode(on ? 'loop' : 'next');
      return this;
    }

    setLightsOff(on) {
      const next = Boolean(on);
      if (this.state.lightsOff === next) return this;
      this.state.lightsOff = next;
      this.el.root.dataset.lightsOff = next ? 'true' : 'false';
      if (next) {
        if (!this._lightsBackdrop) {
          const bd = document.createElement('div');
          bd.className = 'mp-lights-backdrop';
          bd.addEventListener('click', () => this.setLightsOff(false));
          document.body.appendChild(bd);
          this._lightsBackdrop = bd;
        }
        requestAnimationFrame(() => this._lightsBackdrop && this._lightsBackdrop.classList.add('is-open'));
      } else if (this._lightsBackdrop) {
        this._lightsBackdrop.classList.remove('is-open');
      }
      this._syncSettingUi();
      this._emit('lightsoffchange', next);
      return this;
    }

    setWidescreen(on) {
      const next = Boolean(on);
      if (this.state.widescreen === next) return this;
      if (next && this.state.webFullscreen) this.setWebFullscreen(false);
      this.state.widescreen = next;
      this._syncScreenAttr();
      this._emit('widescreenchange', next);
      return this;
    }

    setWebFullscreen(on) {
      const next = Boolean(on);
      if (this.state.webFullscreen === next) return this;
      if (next && this.state.fullscreen) this.toggleFullscreen();
      this.state.webFullscreen = next;
      this._syncScreenAttr();
      this._emit('webfullscreenchange', next);
      return this;
    }

    toggleFullscreen() {
      const el = this.el.root;
      if (getFullscreenEl()) {
        const exit = document.exitFullscreen || document.webkitExitFullscreen;
        if (exit) exit.call(document).catch?.(() => {});
      } else {
        const req = el.requestFullscreen || el.webkitRequestFullscreen;
        if (req) req.call(el).catch?.(() => {});
      }
      return this;
    }

    togglePip() {
      const v = this.el.video;
      if (!document.pictureInPictureEnabled) return this;
      if (document.pictureInPictureElement === v) {
        document.exitPictureInPicture().catch(() => {});
      } else if (v.requestPictureInPicture) {
        v.requestPictureInPicture().catch(() => {});
      }
      return this;
    }

    getCurrentTime() { return Number(this.el.video.currentTime) || 0; }
    getDuration() {
      const d = Number(this.el.video.duration);
      if (Number.isFinite(d) && d > 0) return d;
      return this.state.durationHint || 0;
    }
    get video() { return this.el.video; }

    destroy() {
      if (this._destroyed) return;
      this._maybeSavePosition(true);
      this._destroyed = true;
      this._endLongPress();
      this._resetPreviewVideo();
      this.setLightsOff(false);
      if (this._lightsBackdrop) {
        this._lightsBackdrop.remove();
        this._lightsBackdrop = null;
      }
      clearTimeout(this._hideTimer);
      clearTimeout(this._popupTimer);
      clearTimeout(this._clickTimer);
      clearTimeout(this._hintTimer);
      clearInterval(this._clockTimer);
      this._stopStatsLoop();

      if (this._mediaCleanup) {
        try { this._mediaCleanup(); } catch {}
        this._mediaCleanup = null;
      }
      this._cleanups.forEach(fn => { try { fn(); } catch {} });
      this._cleanups.length = 0;

      const v = this.el.video;
      v.pause();
      v.removeAttribute('src');
      try { v.load(); } catch {}

      this._emit('destroy');
      this._events.clear();
      this.el.root.remove();
    }
  }

  Player.create = (container, options) => new Player(container, options);
  Player.version = '1.0.0';
  return Player;
})();

window.MetroPlayer = MetroPlayer;
