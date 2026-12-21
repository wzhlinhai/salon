'use strict';
// AI 浏览器服务（ADR-0017）。容器里的 Chromium 加 playwright-core，外面是一层窄接口：HTTP + JSON，只监听 unix socket。
// 每个请求带会话号；一个会话是一个浏览器上下文（cookie、localStorage 互相隔离）。没有执行任意脚本的接口：
// 页面里只跑下面写死的 READ_PAGE 一个函数。
//
//   node server.js --listen /sock/browser.sock --proxy http://代理:3128 [--write-words 回复,提交] [--post-allow /api/query,host/path]
//   node server.js probe host:port      探测能否连上这个 TCP 地址：能连退出码 0，连不上 1（网络隔离的测试用）
//
// 接口（都是 POST，请求体 JSON，应答 JSON；出错是 {"error": "..."}，状态码 400、404、403、409、429、500）：
//   /start      {session, mode: "readonly"|"login", storageState?}   开会话
//   /open       {session, url}                                       打开 http(s) 网址
//   /read       {session}                                            页面可读文字和可点元素编号
//   /click      {session, ref}                                       点元素；只读模式下名字含写操作字样的拒绝（403）
//   /back       {session}                                            后退
//   /screenshot {session}                                            截图（PNG，仅登录模式）
//   /click_at   {session, x, y}  /type {session, text}  /press {session, key}   仅登录模式
//   /export     {session}                                            导出 storageState
//   /close      {session}                                            关会话
//   GET /healthz
// 只读模式另在上下文里拦请求：非 GET、HEAD、OPTIONS 的请求只放行 --post-allow 里的路径，其余在浏览器内 abort；WebSocket 一律关掉。登录模式不拦。

const http = require('node:http');
const fs = require('node:fs');
const net = require('node:net');
const { chromium } = require('playwright-core');

const DEFAULT_WRITE_WORDS = ['回复', '提交', '核销', '删除', '确认', '保存', '发布', '退款', '撤销', '修改'];
const CHROMIUM = '/usr/bin/chromium-headless-shell';
const VIEWPORT = { width: 1280, height: 800 };
const MAX_BODY = 4 * 1024 * 1024;
const MAX_TEXT = 200000;
const MAX_REFS = 200;
const MAX_PAGES_PER_SESSION = 5;
const SESSION_ID = /^[A-Za-z0-9_-]{1,64}$/;

class HttpError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

function parseArgs(argv) {
  const opts = { listen: '', proxy: '', writeWords: DEFAULT_WRITE_WORDS, postAllow: [], maxSessions: 4, idleSeconds: 600 };
  const list = (v) => v.split(',').map((s) => s.trim()).filter(Boolean);
  for (let i = 0; i < argv.length; i += 2) {
    const [flag, value] = [argv[i], argv[i + 1]];
    if (value === undefined) throw new Error(`missing value for ${flag}`);
    switch (flag) {
      case '--listen': opts.listen = value; break;
      case '--proxy': opts.proxy = value; break;
      case '--write-words': if (list(value).length) opts.writeWords = list(value); break;
      case '--post-allow': opts.postAllow = list(value); break;
      case '--max-sessions': opts.maxSessions = Number(value); break;
      case '--idle-seconds': opts.idleSeconds = Number(value); break;
      default: throw new Error(`unknown flag ${flag}`);
    }
  }
  if (!opts.listen || !opts.proxy) throw new Error('--listen and --proxy are required');
  return opts;
}

// 页面里跑的唯一一段代码：给可见的可点元素编号（写在 data-salon-ref 上，每次 read 重新编），并取页面文字。
function READ_PAGE(maxRefs) {
  document.querySelectorAll('[data-salon-ref]').forEach((e) => e.removeAttribute('data-salon-ref'));
  const selector = 'a[href], button, input[type=button], input[type=submit], input[type=reset], input[type=checkbox], input[type=radio], select, summary, [role=button], [role=link], [role=tab], [role=menuitem], [onclick]';
  const refs = [];
  for (const el of document.querySelectorAll(selector)) {
    const rect = el.getBoundingClientRect();
    const style = getComputedStyle(el);
    if (rect.width === 0 || rect.height === 0 || style.visibility === 'hidden' || style.display === 'none') continue;
    if (refs.length >= maxRefs) break;
    const ref = refs.length + 1;
    el.setAttribute('data-salon-ref', String(ref));
    const tag = el.tagName.toLowerCase();
    const role = el.getAttribute('role') || (tag === 'a' ? 'link' : tag === 'input' ? el.type : tag);
    const name = (el.getAttribute('aria-label') || el.innerText || el.value || el.title || '').replace(/\s+/g, ' ').trim().slice(0, 80);
    refs.push({ ref, role, name, href: tag === 'a' ? el.href : undefined });
  }
  return { url: location.href, title: document.title, text: document.body ? document.body.innerText : '', refs };
}

// 点击前要核对的名字：元素自己和所有后代的 aria-label、title、alt、value 和 aria-labelledby 指向的文字，
// 元素自己的可见文字，以及指向它的 label（label[for=id]，即 el.labels）的文字。图标按钮的名字常在子元素的 img alt 上。
function NAMES_OF(el) {
  const out = [el.innerText, el.textContent];
  for (const n of [el, ...el.querySelectorAll('*')]) {
    for (const a of ['aria-label', 'title', 'alt', 'value']) out.push(n.getAttribute(a));
    for (const id of (n.getAttribute('aria-labelledby') || '').split(/\s+/)) {
      const t = id && document.getElementById(id);
      if (t) out.push(t.textContent);
    }
  }
  for (const l of el.labels || []) out.push(l.textContent);
  return out.filter((s) => typeof s === 'string' && s !== '');
}

// 比较前规整：全角转半角、转小写、去掉所有空白和零宽字符（「回　复」「回 复」都算「回复」）。
const normalize = (s) => s.normalize('NFKC').toLowerCase().replace(/[\s\u200b-\u200d\u2060\ufeff]/g, '');

function main() {
  if (process.argv[2] === 'probe') return probe(process.argv[3]);
  const opts = parseArgs(process.argv.slice(2));
  const sessions = new Map();
  let browser;

  const postAllowed = (url) => opts.postAllow.includes(url.pathname) || opts.postAllow.includes(url.host + url.pathname);

  // 只读模式里放行的非 GET 请求（白名单里的 POST 查询）：自己发出去，应答是 307/308（浏览器会带着方法和请求体转去别处，
  // 而转去的那一跳不再经过上面的检查）就拒绝；其余原样交给浏览器。
  async function forwardAllowedWrite(route, session) {
    const response = await route.fetch({ maxRedirects: 0 }).catch(() => null);
    if (!response) return route.abort();
    if (response.status() === 307 || response.status() === 308) {
      console.log(`blocked redirect ${response.status()} of ${route.request().method()} ${new URL(route.request().url()).host} in session ${session}`);
      return route.abort();
    }
    return route.fulfill({ response });
  }

  async function newSession({ session, mode, storageState }) {
    if (!SESSION_ID.test(session || '')) throw new HttpError(400, 'session must be 1-64 characters of letters, digits, _ or -');
    if (mode !== 'readonly' && mode !== 'login') throw new HttpError(400, 'mode must be readonly or login');
    if (sessions.has(session)) throw new HttpError(409, 'session already exists');
    if (sessions.size >= opts.maxSessions) throw new HttpError(429, 'too many sessions');
    // 检查通过后立刻同步占位（下面第一个 await 之前）：并发的 start 才数得对、也不会覆盖同名会话。其他调用排在 s.queue 后面，等建好再跑。
    const s = { id: session, mode, context: null, page: null, queue: null, timer: null };
    sessions.set(session, s);
    const ready = (async () => {
      try {
        try {
          s.context = await browser.newContext({
            viewport: VIEWPORT, storageState: storageState || undefined, acceptDownloads: false, serviceWorkers: 'block', locale: 'zh-CN',
          });
        } catch (err) {
          if (storageState) throw new HttpError(400, 'invalid storageState');
          throw err;
        }
        const context = s.context;
        await context.route('**/*', (route) => {
          const request = route.request();
          let url;
          try { url = new URL(request.url()); } catch { return route.abort(); }
          if (url.protocol !== 'http:' && url.protocol !== 'https:') return route.abort();
          if (mode === 'readonly' && !['GET', 'HEAD', 'OPTIONS'].includes(request.method()) && !postAllowed(url)) {
            console.log(`blocked ${request.method()} ${url.host} in session ${session}`);
            return route.abort();
          }
          if (mode === 'readonly' && !['GET', 'HEAD', 'OPTIONS'].includes(request.method())) return forwardAllowedWrite(route, session);
          return route.continue();
        });
        // 只读模式不开 WebSocket（它不走上面的请求拦截，没法区分读写）。
        if (mode === 'readonly') await context.routeWebSocket(/.*/, (ws) => {
          let host = 'invalid';
          try { host = new URL(ws.url()).host; } catch { /* 无法解析的地址不写原文 */ }
          console.log(`blocked websocket ${host} in session ${session}`);
          ws.close();
        });
        context.on('page', (page) => {
          if (context.pages().length > MAX_PAGES_PER_SESSION) { page.close().catch(() => {}); return; }
          s.page = page;
          // 弹出页关掉后退回还开着的最后一页，免得 s.page 指向已关闭的页面。
          page.on('close', () => {
            if (s.page !== page) return;
            const open = context.pages();
            if (open.length) s.page = open[open.length - 1];
          });
        });
        s.page = await context.newPage();
        touch(s);
      } catch (err) {
        sessions.delete(session);
        clearTimeout(s.timer);
        if (s.context) await s.context.close().catch(() => {});
        throw err;
      }
    })();
    s.queue = ready.catch(() => {});
    await ready;
    return s;
  }

  function touch(s) {
    clearTimeout(s.timer);
    s.timer = setTimeout(() => enqueue(s, () => closeSession(s.id)).catch(() => {}), opts.idleSeconds * 1000);
  }

  async function closeSession(id) {
    const s = sessions.get(id);
    if (!s) return;
    sessions.delete(id);
    clearTimeout(s.timer);
    if (s.context) await s.context.close();
  }

  // 同一会话的调用排队，不并发操作同一个页面；闲置超时的关闭也排在进行中的调用后面。
  function enqueue(s, run) {
    const next = s.queue.then(run, run);
    s.queue = next.catch(() => {});
    return next;
  }

  function need(body) {
    const s = sessions.get(body.session);
    if (!s) throw new HttpError(404, 'no such session');
    touch(s);
    return s;
  }

  function loginOnly(s) {
    if (s.mode !== 'login') throw new HttpError(403, 'only allowed in login mode');
  }

  const summary = async (s) => ({ url: s.page.url(), title: await s.page.title() });
  // 点击、按键之后等页面稳定：先让可能的跳转开始，再等加载完成和网络空闲（最多几秒，等不到也照常返回）。
  const settle = async (page) => {
    await page.waitForTimeout(300);
    await page.waitForLoadState('load', { timeout: 5000 }).catch(() => {});
    await page.waitForLoadState('networkidle', { timeout: 3000 }).catch(() => {});
  };

  const handlers = {
    async start(body) {
      await newSession(body);
      return { ok: true };
    },
    async open(body) {
      const s = need(body);
      let url;
      try { url = new URL(String(body.url)); } catch { throw new HttpError(400, 'invalid url'); }
      if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new HttpError(400, 'only http and https urls');
      try {
        await s.page.goto(url.href, { waitUntil: 'domcontentloaded', timeout: 20000 });
      } catch (err) {
        throw new HttpError(502, `cannot open: ${String(err.message).split('\n')[0]}`);
      }
      await settle(s.page);
      return summary(s);
    },
    async read(body) {
      const s = need(body);
      // 页面正在跳转时执行上下文会被销毁：等它加载完再读，最多试三次。
      let out;
      for (let attempt = 1; ; attempt++) {
        try {
          out = await s.page.evaluate(READ_PAGE, MAX_REFS);
          break;
        } catch (err) {
          if (attempt === 3) throw new HttpError(502, `cannot read: ${String(err.message).split('\n')[0]}`);
          await s.page.waitForLoadState('domcontentloaded', { timeout: 5000 }).catch(() => {});
        }
      }
      out.text = out.text.slice(0, MAX_TEXT);
      return out;
    },
    async click(body) {
      const s = need(body);
      if (!Number.isInteger(body.ref) || body.ref < 1) throw new HttpError(400, 'ref must be a positive integer from the last read');
      const target = s.page.locator(`[data-salon-ref="${body.ref}"]`);
      if ((await target.count()) !== 1) throw new HttpError(404, 'no such ref: read the page again');
      if (s.mode === 'readonly') {
        const names = await target.evaluate(NAMES_OF);
        const normalized = names.map(normalize);
        const word = opts.writeWords.find((w) => normalized.some((n) => n.includes(normalize(w))));
        if (word) throw new HttpError(403, `refused: the element mentions a write action (${word})`);
      }
      await target.click({ timeout: 5000 }).catch((err) => { throw new HttpError(502, `cannot click: ${String(err.message).split('\n')[0]}`); });
      await settle(s.page);
      return summary(s);
    },
    async back(body) {
      const s = need(body);
      const response = await s.page.goBack({ waitUntil: 'domcontentloaded', timeout: 10000 }).catch(() => null);
      if (!response && s.page.url() === 'about:blank') throw new HttpError(409, 'nothing to go back to');
      await settle(s.page);
      return summary(s);
    },
    async screenshot(body) {
      const s = need(body);
      loginOnly(s);
      return { png: (await s.page.screenshot({ type: 'png' })).toString('base64') };
    },
    async click_at(body) {
      const s = need(body);
      loginOnly(s);
      const { x, y } = body;
      if (!Number.isInteger(x) || !Number.isInteger(y) || x < 0 || y < 0 || x >= VIEWPORT.width || y >= VIEWPORT.height) throw new HttpError(400, 'x and y must be integers inside the viewport');
      await s.page.mouse.click(x, y);
      await settle(s.page);
      return summary(s);
    },
    async type(body) {
      const s = need(body);
      loginOnly(s);
      if (typeof body.text !== 'string' || body.text.length > 200) throw new HttpError(400, 'text must be a string of at most 200 characters');
      await s.page.keyboard.type(body.text);
      return { ok: true };
    },
    async press(body) {
      const s = need(body);
      loginOnly(s);
      if (typeof body.key !== 'string' || !/^[A-Za-z0-9+]{1,30}$/.test(body.key)) throw new HttpError(400, 'invalid key');
      await s.page.keyboard.press(body.key);
      await settle(s.page);
      return summary(s);
    },
    async export(body) {
      const s = need(body);
      return { storageState: await s.context.storageState() };
    },
    async close(body) {
      if (!sessions.has(body.session)) throw new HttpError(404, 'no such session');
      await closeSession(body.session);
      return { ok: true };
    },
  };

  const server = http.createServer(async (req, res) => {
    const send = (status, payload, type = 'application/json') => {
      res.writeHead(status, { 'Content-Type': type });
      res.end(type === 'application/json' ? JSON.stringify(payload) : payload);
    };
    try {
      if (req.method === 'GET' && req.url === '/healthz') return send(browser && browser.isConnected() ? 200 : 503, { ok: !!browser });
      const name = req.url.slice(1);
      if (req.method !== 'POST' || !Object.hasOwn(handlers, name)) throw new HttpError(404, 'no such endpoint');
      const chunks = [];
      let size = 0;
      for await (const chunk of req) {
        size += chunk.length;
        if (size > MAX_BODY) throw new HttpError(400, 'request too large');
        chunks.push(chunk);
      }
      let body;
      try { body = JSON.parse(Buffer.concat(chunks).toString() || '{}'); } catch { throw new HttpError(400, 'invalid json'); }
      if (body === null || typeof body !== 'object') throw new HttpError(400, 'invalid json');
      const s = sessions.get(body.session);
      const run = () => handlers[name](body);
      let result;
      if (s && name !== 'start') {
        result = await enqueue(s, run);
      } else {
        result = await run();
      }
      if (name === 'screenshot') return send(200, Buffer.from(result.png, 'base64'), 'image/png');
      return send(200, result);
    } catch (err) {
      if (err instanceof HttpError) return send(err.status, { error: err.message });
      console.error(err);
      return send(500, { error: 'internal error' });
    }
  });

  (async () => {
    browser = await chromium.launch({
      executablePath: CHROMIUM,
      headless: true,
      proxy: { server: opts.proxy },
      args: ['--no-sandbox', '--disable-dev-shm-usage', '--disable-gpu', '--disable-background-networking', '--proxy-bypass-list=<-loopback>'],
    });
    browser.on('disconnected', () => { console.error('chromium exited'); process.exit(1); });
    try { fs.unlinkSync(opts.listen); } catch { /* 没有旧 socket */ }
    server.listen(opts.listen, () => {
      fs.chmodSync(opts.listen, 0o600);
      console.log(`browser service listening on ${opts.listen}, post-allow ${JSON.stringify(opts.postAllow)}`);
    });
  })().catch((err) => { console.error(err); process.exit(1); });
  for (const sig of ['SIGTERM', 'SIGINT']) process.on(sig, () => process.exit(0));
}

function probe(addr) {
  const idx = (addr || '').lastIndexOf(':');
  if (idx < 0) process.exit(2);
  const socket = net.connect({ host: addr.slice(0, idx).replace(/^\[|\]$/g, ''), port: Number(addr.slice(idx + 1)), timeout: 3000 });
  socket.on('connect', () => process.exit(0));
  socket.on('timeout', () => process.exit(1));
  socket.on('error', () => process.exit(1));
}

main();
