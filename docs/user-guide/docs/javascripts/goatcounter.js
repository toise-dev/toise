(function () {
  'use strict';

  /* 1. Configure GoatCounter (merge with any existing config). */
  window.goatcounter = window.goatcounter || {};
  window.goatcounter.endpoint = window.goatcounter.endpoint || 'https://toise.goatcounter.com/count';
  window.goatcounter.no_onload = true;

  /* 2. Inject count.js once. */
  if (!document.querySelector('script[src="https://gc.zgo.at/count.js"]')) {
    var s = document.createElement('script');
    s.async = true;
    s.src = 'https://gc.zgo.at/count.js';
    document.head.appendChild(s);
  }

  /* --- shared helpers --- */

  function closest(el, sel) {
    while (el && el !== document) {
      if (el.matches && el.matches(sel)) return el;
      el = el.parentNode;
    }
    return null;
  }

  function slug(text, max) {
    var s = (text || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');
    return s.slice(0, max);
  }

  function title(el) {
    var t = (el.textContent || el.getAttribute('aria-label') || '').replace(/\s+/g, ' ').replace(/^\s+|\s+$/g, '');
    return t.slice(0, 80);
  }

  function send(path, t) {
    if (!window.goatcounter || typeof window.goatcounter.count !== 'function') return;
    try {
      window.goatcounter.count({ path: path, title: t, event: true });
    } catch (e) {}
  }

  /* 3. Page views: queue paths, flush when count() becomes available. */
  var queue = [];
  var lastPath = null;
  var elapsed = 0;
  var polling = false;

  function trackPage() {
    var path = location.pathname + location.search;
    if (path === lastPath) return; /* guard against duplicate emissions */
    lastPath = path;
    queue.push(path);
    if (!polling) { polling = true; elapsed = 0; flush(); }
  }

  function flush() {
    if (!queue.length) { polling = false; return; }
    if (!window.goatcounter || typeof window.goatcounter.count !== 'function') {
      elapsed += 200;
      if (elapsed < 10000) {
        setTimeout(flush, 200);
      } else {
        queue = []; /* give up after 10 s */
        polling = false;
      }
      return;
    }
    while (queue.length) {
      var p = queue.shift();
      try {
        window.goatcounter.count({ path: p });
      } catch (e) {}
    }
    polling = false;
  }

  if (typeof document$ !== 'undefined' && document$ && typeof document$.subscribe === 'function') {
    document$.subscribe(function () { trackPage(); });
  } else if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', trackPage);
  } else {
    trackPage();
  }

  /* 4. Click events. */
  function handleClick(e) {
    var el = e.target && e.target.nodeType === 1 ? e.target : null;
    if (!el) return;

    if (closest(el, '[data-goatcounter-click]')) return;

    var a = closest(el, 'a[href]');
    if (a) {
      var href = a.getAttribute('href');
      var path, hash;
      if (a.hostname && a.hostname !== location.hostname) {
        path = 'out-' + a.hostname + a.pathname.replace(/\/+$/, '');
      } else if (href.charAt(0) === '#' || (a.pathname === location.pathname && a.hash)) {
        hash = a.hash || href;
        path = 'anchor-' + hash.replace(/^#/, '');
      } else {
        path = 'nav-' + a.pathname;
      }
      send(path, title(a));
      return;
    }

    var btn = closest(el, 'button');
    if (btn) {
      var raw = btn.textContent.replace(/\s+/g, '') ? btn.textContent : (btn.getAttribute('aria-label') || btn.getAttribute('title'));
      var s = slug(raw, 60);
      if (s) send('button-' + s, title(btn));
    }
  }

  function handleToggle(e) {
    var el = e.target;
    if (!el || el.tagName !== 'DETAILS' || !el.open) return;
    var sum = el.querySelector('summary');
    var s = slug(sum ? sum.textContent : el.textContent, 60);
    if (s) send('open-' + s, title(sum || el));
  }

  document.addEventListener('click', handleClick, true);
  document.addEventListener('toggle', handleToggle, true);
})();