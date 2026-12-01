// Shared client code for presenter.html and audience.html.
const token = new URLSearchParams(location.search).get('token') || '';
const withToken = path => path + (path.includes('?') ? '&' : '?') + 'token=' + encodeURIComponent(token);
const $ = id => document.getElementById(id);

let cfg = null;
let index = 0;
let slideCount = 1;
let pdfDoc = null;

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
  if (cfg.mode !== 'pdf') return;

  const pdfjs = await import('/pdfjs/pdf.min.mjs');
  pdfjs.GlobalWorkerOptions.workerSrc = '/pdfjs/pdf.worker.min.mjs';
  const asset = dir => new URL('/pdfjs/' + dir + '/', location.href).href;
  pdfDoc = await pdfjs.getDocument({
    url: new URL(withToken('/deck.pdf'), location.href).href,
    wasmUrl: asset('wasm'),
    standardFontDataUrl: asset('standard_fonts'),
    iccUrl: asset('iccs'),
    isEvalSupported: false,
  }).promise;
  if (pdfDoc.numPages !== slideCount) {
    console.warn('server counted ' + slideCount + ' slides, pdf.js sees ' + pdfDoc.numPages);
  }
}

// Shows slide i inside root, re-rendering whenever root changes size.
function showSlide(root, i) {
  root.dataset.slide = i;
  root.querySelector('.no-more')?.remove();
  watchSize(root);

  if (cfg.mode === 'images') {
    let img = root.querySelector('img');
    if (!img) {
      img = document.createElement('img');
      img.alt = 'Slide';
      root.appendChild(img);
    }
    const src = withToken('/slide/' + i);
    if (img.getAttribute('src') !== src) img.src = src;
    return Promise.resolve();
  }
  return renderPdfPage(root, i).catch(err => {
    console.error('render failed:', err);
    showEnd(root, 'Could not render slide ' + (i + 1));
  });
}

// Renders into an off-screen canvas and swaps it in when done, so slides never flash blank.
async function renderPdfPage(root, i) {
  const seq = root._seq = (root._seq || 0) + 1;
  const page = await pdfDoc.getPage(Math.min(i + 1, pdfDoc.numPages));
  const box = root.getBoundingClientRect();
  const base = page.getViewport({ scale: 1 });
  const fit = Math.min(box.width / base.width, box.height / base.height) || 1;
  const viewport = page.getViewport({ scale: fit * (window.devicePixelRatio || 1) });
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.floor(viewport.width));
  canvas.height = Math.max(1, Math.floor(viewport.height));
  await page.render({ canvas, viewport }).promise;
  if (root._seq !== seq || root.dataset.slide !== String(i)) return; // superseded by a newer render
  root.querySelectorAll('canvas').forEach(c => c.remove());
  root.appendChild(canvas);
}

function watchSize(root) {
  if (root._observer) return;
  let timer;
  root._observer = new ResizeObserver(() => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      if (cfg.mode === 'pdf' && root.dataset.slide !== undefined) showSlide(root, Number(root.dataset.slide));
    }, 150);
  });
  root._observer.observe(root);
}

function showEnd(root, text) {
  delete root.dataset.slide;
  root._seq = (root._seq || 0) + 1; // drop any render still in flight
  root.querySelectorAll('canvas, img').forEach(n => n.remove());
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
