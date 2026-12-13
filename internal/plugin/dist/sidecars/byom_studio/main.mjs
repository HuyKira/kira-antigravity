import { readFileSync, statSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { SidecarApp, Response } from 'sidecar_sdk';

const DEFAULT_PORT = 24181;

// Candidate vault locations, mirroring config.DefaultConfigDir(): an explicit
// KIRA_AG_CONFIG_DIR wins, then the OS-native user config dir (Application
// Support on macOS), then a plain ~/.config fallback.
function configDirs() {
  const dirs = [];
  const env = (process.env.KIRA_AG_CONFIG_DIR || '').trim();
  if (env) dirs.push(env);
  dirs.push(join(homedir(), 'Library', 'Application Support', 'kira-antigravity'));
  dirs.push(join(homedir(), '.config', 'kira-antigravity'));
  return dirs;
}

// resolveGateway reads the saved vault so the sidecar follows whatever port
// the gateway actually bound instead of assuming a hardcoded one.
function resolveGateway() {
  for (const dir of configDirs()) {
    try {
      const cfg = JSON.parse(readFileSync(join(dir, 'config.json'), 'utf8'));
      const host = (cfg?.server?.host || '127.0.0.1').trim() || '127.0.0.1';
      const port = Number(cfg?.server?.port) || DEFAULT_PORT;
      return `http://${host}:${port}`;
    } catch (_) {
      // Missing or unreadable vault: try the next candidate directory.
    }
  }
  return `http://127.0.0.1:${DEFAULT_PORT}`;
}

const GATEWAY = (process.env.KIRA_AG_URL || resolveGateway()).replace(/\/+$/, '');

async function proxyGateway(path, opts = {}, timeoutMs = 20000) {
  try {
    const res = await fetch(`${GATEWAY}${path}`, {
      ...opts,
      headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
      signal: AbortSignal.timeout(timeoutMs),
    });
    const text = await res.text();
    let data;
    try {
      data = JSON.parse(text);
    } catch {
      data = { raw: text };
    }
    return new Response(JSON.stringify(data), {
      status: res.status,
      contentType: 'application/json; charset=utf-8',
    });
  } catch (err) {
    return new Response(JSON.stringify({ offline: true, error: String(err?.message || err) }), {
      status: 503,
      contentType: 'application/json; charset=utf-8',
    });
  }
}

const HTML_PATH = new URL('./ui.html', import.meta.url);
let htmlCache = { mtimeMs: -1, html: null };

function loadHTML() {
  try {
    const mtimeMs = statSync(HTML_PATH).mtimeMs;
    if (htmlCache.html === null || mtimeMs !== htmlCache.mtimeMs) {
      htmlCache = { mtimeMs, html: readFileSync(HTML_PATH, 'utf8') };
    }
  } catch (err) {
    if (htmlCache.html === null) throw err;
  }
  return htmlCache.html;
}

const app = new SidecarApp();

app.page('/', () => new Response(loadHTML(), { contentType: 'text/html; charset=utf-8' }));

// Read: gateway overview + the Kira provider config (API responses mask secrets).
app.api('/api/overview', () => proxyGateway('/api/v1/overview'), 'GET');
app.api('/api/config', () => proxyGateway('/api/v1/config'), 'GET');

// Write: save the API key (also fetches the Kira catalog), refresh the catalog,
// and persist which models are enabled.
app.api('/api/keys', () => proxyGateway('/api/v1/kira/keys'), 'GET');
app.api('/api/keys/remove', (data) => proxyGateway('/api/v1/kira/keys/remove', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}), 'POST');
app.api('/api/keys/reveal', (data) => proxyGateway('/api/v1/kira/keys/reveal', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}), 'POST');
app.api('/api/keys/rotation', (data) => proxyGateway('/api/v1/kira/keys/rotation', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}), 'POST');
app.api('/api/key', (data) => proxyGateway('/api/v1/kira/key', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}, 50000), 'POST');
app.api('/api/models/refresh', (data) => proxyGateway('/api/v1/kira/models/refresh', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}, 50000), 'POST');
app.api('/api/models', (data) => proxyGateway('/api/v1/kira/models', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}), 'POST');
app.api('/api/model', (data) => proxyGateway('/api/v1/kira/model', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}), 'POST');
app.api('/api/test', (data) => proxyGateway('/api/v1/providers/test', {
  method: 'POST',
  body: JSON.stringify(data || {}),
}, 50000), 'POST');

app.run();
