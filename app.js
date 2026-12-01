// Shared client code for presenter.html and audience.html.
const token = new URLSearchParams(location.search).get('token') || '';
const withToken = path => path + (path.includes('?') ? '&' : '?') + 'token=' + encodeURIComponent(token);
const $ = id => document.getElementById(id);

let cfg = null;
let index = 0;
let slideCount = 1;

async function api(path, body) {
  const opts = body === undefined ? undefined : {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  };
  const r = await fetch(withToken(path), opts);
  if (!r.ok) throw new Error(r.status + ' ' + (await r.text()));
  return r.json();
}

async function loadConfig() {
  cfg = await api('/config');
  slideCount = Math.max(1, cfg.slideCount || 1);
}

function slideSrc(i) {
  if (cfg.mode === 'images') return withToken('/slide/' + i);
  // #page + view=Fit snaps to the page bounds; the rest hides the viewer chrome.
  return withToken('/deck.pdf') + '#page=' + (i + 1) +
    '&view=Fit&pagemode=none&toolbar=0&navpanes=0&scrollbar=0';
}

// Shows slide i inside root.
function showSlide(root, i) {
  root.querySelector('.no-more')?.remove();

  if (cfg.mode === 'images') {
    let img = root.querySelector('img');
    if (!img) {
      img = document.createElement('img');
      img.alt = 'Slide';
      root.appendChild(img);
    }
    const src = slideSrc(i);
    if (img.getAttribute('src') !== src) img.src = src;
    return;
  }

  // Browsers ignore #page changes on a loaded PDF viewer, so each slide gets a fresh frame.
  // The old frame stays underneath until the new one loads, then is removed so viewers don't pile up.
  const frame = document.createElement('iframe');
  frame.setAttribute('scrolling', 'no');
  frame.src = slideSrc(i);
  root.appendChild(frame);
  const prune = () => {
    if (!frame.isConnected) return;
    const frames = [...root.querySelectorAll('iframe')];
    frames.slice(0, frames.indexOf(frame)).forEach(f => f.remove());
  };
  frame.addEventListener('load', prune, { once: true });
  setTimeout(prune, 2000); // some PDF viewers never fire load
}

function showEnd(root, text) {
  root.querySelectorAll('iframe, img').forEach(n => n.remove());
  if (root.querySelector('.no-more')) return;
  const node = document.createElement('div');
  node.className = 'no-more';
  node.textContent = text;
  root.appendChild(node);
}

function goTo(i) {
  i = Math.max(0, Math.min(slideCount - 1, i));
  index = i; // optimistic, so fast repeated key presses each advance a slide
  return api('/api/goto', { index: i }).catch(err => console.error('goto failed:', err));
}

function connectEvents(onState) {
  const es = new EventSource(withToken('/events'));
  const handle = e => {
    const st = JSON.parse(e.data);
    index = st.index;
    slideCount = st.slides;
    onState(st);
  };
  es.addEventListener('state', handle);
  es.addEventListener('timer', handle);
  // EventSource reconnects on its own; flag the gap so the presenter notices a dead server.
  es.onopen = () => document.body.classList.remove('disconnected');
  es.onerror = () => document.body.classList.add('disconnected');
}

function toggleFullscreen() {
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => { });
  } else {
    document.documentElement.requestFullscreen?.().catch(() => { });
  }
}

// extra(key) handles page-specific keys and returns true when it used the key.
function bindKeys(extra) {
  window.addEventListener('keydown', e => {
    if (e.ctrlKey || e.metaKey || e.altKey) return; // leave browser shortcuts (Ctrl+R, Ctrl+F, ...) alone
    const k = e.key;
    let handled = true;
    if (['ArrowRight', 'ArrowDown', ' ', 'PageDown'].includes(k)) goTo(index + 1);
    else if (['ArrowLeft', 'ArrowUp', 'Backspace', 'PageUp'].includes(k)) goTo(index - 1);
    else if (k === 'Home') goTo(0);
    else if (k === 'End') goTo(slideCount - 1);
    else if (k === 'f' || k === 'F') toggleFullscreen();
    else handled = extra ? extra(k) : false;
    if (handled) e.preventDefault();
  });
  // Clicking a button must not focus it, or a later Space press would both click it and advance.
  document.querySelectorAll('button').forEach(b => b.addEventListener('mousedown', e => e.preventDefault()));
}

function fail(err) {
  document.body.textContent = 'Error: ' + (err.message || err);
  document.body.style.color = '#f88';
}
