// Uji bahasa antarmuka: web/i18n.js, katalog web/i18n-en-*.js, dan cara skrip halaman memakai tr / trc / trHost.
// Aturannya (R1-R9) ada di rencana/desain/i18n.md. Skrip halaman dibaca dengan parser JavaScript bawaan Node.
//
// Jalankan: BD_I18N_STRICT=1 node tests/i18n.test.js     seperti di gerbang dan CI: teks tanpa versi Inggris = gagal
//           node tests/i18n.test.js                      selagi mengerjakan teks: yang belum beres hanya peringatan
//           node tests/i18n.test.js --base COMMIT [--new TEKS ...]
//                kalimat Indonesia di web/ harus sama dengan di COMMIT; yang sengaja baru atau diganti disebut di --new.
//                Dibuat untuk membungkus teks lama dengan tr(): COMMIT harus dari sebelum teksnya dibungkus
//           node tests/i18n.test.js --dump               tiap teks dengan versi Inggrisnya, untuk dibaca orang
// Parsernya butuh `node --expose-internals`; tanpa opsi itu berkas ini menjalankan dirinya sekali lagi dengannya.
'use strict';
const assert = require('node:assert');
const { execFileSync, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const goFile = require('./go-file');
const WEB = path.join(ROOT, 'web');
const lf = (s) => s.replace(/\r\n/g, '\n'); // runner Windows mengambil sumber dengan CRLF
const read = (name) => lf(fs.readFileSync(path.join(WEB, name), 'utf8'));
const exists = (name) => fs.existsSync(path.join(WEB, name));

// skrip halaman -> katalognya. bangun.* (halaman /bangun) ikut diperiksa begitu ada.
const SCOPES = { shell: ['shell.js'], app: ['app.js', 'clip.js'], misc: ['term.js', 'feedback.js', 'webhub.js', 'mickam.js', 'touch.js', 'droid.js'], bangun: ['bangun.js'], google: ['google.js'], situs: ['situs.js', 'unduh.js'] };
const NO_TEXT = ['theme.js', 'i18n.js', 'i18n-dom.js', 'pake.js', 'acctauth.js', 'qr.js', 'mickam-suara.js', 'pemandangan-data.js', 'pemandangan.js', 'overlay.js', 'sambut.js']; // skrip halaman tanpa teks antarmuka
const CATALOGS = ['html', 'shell', 'app', 'misc', 'bangun', 'google', 'situs', 'host'];
const PAGE_CAT = { 'index.html': 'html', 'bangun.html': 'bangun', 'google.html': 'google', 'situs.html': 'situs', 'unduh.html': 'situs', 'keamanan.html': 'situs', 'bantuan.html': 'situs', 'lisensi.html': 'situs', 'privasi.html': 'situs', 'syarat.html': 'situs' }; // halaman -> katalog teks tetapnya
const PAGES = Object.keys(PAGE_CAT);
const ID_PAGES = ['admin.html']; // tetap berbahasa Indonesia
const ATTRS = ['title', 'aria-label', 'placeholder', 'alt', 'data-drop'];

// ---------- katalog ----------
const holes = (s) => [...s.matchAll(/\{([A-Za-z_]\w*)\}/g)].map((m) => m[1]);
const sameHoles = (a, b) => [...new Set(holes(a))].sort().join() === [...new Set(holes(b))].sort().join();

// Isi satu berkas katalog: { ui: Map, host: Map, patterns: [[id, en]], problems: [] }
function parseCatalog(name, src) {
  const out = { ui: new Map(), host: new Map(), patterns: [], problems: [] };
  const bad = (m) => out.problems.push('i18n-en-' + name + '.js: ' + m);
  const code = lf(src).split('\n').filter((l) => !/^\s*\/\//.test(l)).join('\n').trim();
  const m = name === 'host'
    ? /^bdLang\.addHost\('en', '(\w+)', \{\n([\s\S]*?)\}, \[\n([\s\S]*)\]\);$/.exec(code)
    : /^bdLang\.add\('en', '(\w+)', \{\n([\s\S]*)\}\);$/.exec(code);
  if (!m || m[1] !== name) { bad('isinya harus satu panggilan bdLang.add' + (name === 'host' ? 'Host' : '') + "('en', '" + name + "', …) dengan satu entri per baris"); return out; }
  const lines = (body, open, close, each) => { // JSON ketat, dan tiap baris satu entri utuh
    try { JSON.parse(open + body + close); } catch (e) { bad('bukan JSON: ' + e.message); return; }
    for (const l of body.split('\n').filter((x) => x.trim())) {
      let v;
      try { v = JSON.parse(open + l.trim().replace(/,$/, '') + close); } catch { bad('bukan satu entri per baris: ' + l.trim()); continue; }
      each(v, l.trim());
    }
  };
  const value = (key, v) => {
    if (typeof v !== 'string' || !v.trim()) return bad('terjemahan kosong: ' + key);
    if (!sameHoles(key, v)) bad('{nama} di terjemahan tidak sama dengan di "' + key + '"');
    if (v.includes('<') && !key.includes('<')) bad('"<" di terjemahan "' + key + '"');
  };
  const table = name === 'host' ? out.host : out.ui;
  lines(m[2], '{', '}', (o, l) => {
    const keys = Object.keys(o);
    if (keys.length !== 1) return bad('bukan satu entri per baris: ' + l);
    const [key] = keys, v = o[key];
    if (key === '__proto__' || !key) return bad('kunci tidak boleh "' + key + '"');
    if (table.has(key)) bad('kunci ganda: ' + key);
    if (Array.isArray(v) && name !== 'host') {
      if (v.length !== 2 || !holes(key).includes('n')) bad('pasangan [satu, banyak] butuh dua bentuk dan {n}: ' + key);
      v.forEach((x) => value(key, x));
    } else value(key, v);
    table.set(key, v);
  });
  if (name === 'host') {
    lines(m[3], '[', ']', (a, l) => {
      if (a.length !== 1 || !Array.isArray(a[0]) || a[0].length !== 2 || a[0].some((x) => typeof x !== 'string')) return bad('pola harus [Indonesia, Inggris], satu per baris: ' + l);
      const [id, en] = a[0], h = holes(id);
      if (!h.length || h.length > 2 || new Set(h).size !== h.length) bad('pola butuh 1 atau 2 {nama} yang berbeda: ' + id);
      value(id, en);
      if (out.patterns.some((p) => p[0] === id)) bad('pola ganda: ' + id);
      out.patterns.push([id, en]);
    });
    for (const v of out.host.values()) if (out.host.has(v)) bad('terjemahan sama dengan sebuah kunci: ' + v);
  }
  return out;
}

// ---------- skrip halaman ----------
let acorn;
const parse = (src) => acorn.parse(src, { ecmaVersion: 'latest', locations: true, allowHashBang: true });
// fn(node, induk, nama kolom di induk, leluhur)
function walk(node, fn, up = [], field = '') {
  fn(node, up[up.length - 1], field, up);
  const next = [...up, node];
  for (const k of Object.keys(node)) {
    for (const c of Array.isArray(node[k]) ? node[k] : [node[k]]) if (c && typeof c.type === 'string') walk(c, fn, next, k);
  }
}
const isStr = (n) => !!n && n.type === 'Literal' && typeof n.value === 'string';
const calls = (n, names) => !!n && n.type === 'CallExpression' && n.callee.type === 'Identifier' && names.includes(n.callee.name);
const TR = ['tr', 'trc'], TRALL = ['tr', 'trc', 'trHost'];
const COMPARE = ['===', '!==', '==', '!='];
const PARSERS = ['includes', 'indexOf', 'lastIndexOf', 'startsWith', 'endsWith', 'match', 'matchAll', 'search', 'split', 'localeCompare', 'test', 'exec', 'has'];
const SVG = /^(<svg>)?<use href="#[\w-]+"\/>(<\/svg>)?$/;

// Semua pemakaian tr / trc di satu skrip, dan pelanggaran aturannya.
function checkScript(file, src) {
  const texts = [], problems = [];
  const bad = (n, m) => problems.push('web/' + file + ':' + n.loc.start.line + ': ' + m);
  walk(parse(src), (n, up, field) => {
    if (n.type === 'Identifier' && TRALL.concat('bdLang').includes(n.name)) {
      const name = (up.type === 'MemberExpression' && field === 'property' && !up.computed)
        || (['Property', 'MethodDefinition', 'PropertyDefinition'].includes(up.type) && field === 'key' && !up.computed);
      const used = (up.type === 'CallExpression' && field === 'callee') || (n.name === 'bdLang' && up.type === 'MemberExpression')
        || (n.name === 'trHost' && up.type === 'CallExpression' && field === 'arguments');
      if (!name && !used) bad(n, n.name + ' dipakai sebagai nama lain, atau tidak langsung dipanggil');
    }
    if (calls(n, TR)) {
      const ctx = n.callee.name === 'trc', args = n.arguments.slice(0, ctx ? 2 : 1), vars = n.arguments[ctx ? 2 : 1];
      if (args.length < (ctx ? 2 : 1) || !args.every(isStr)) return bad(n, n.callee.name + '() butuh teks langsung dalam tanda kutip (bukan +, templat, atau variabel)');
      const s = args[args.length - 1].value;
      if (!s || s.trim() !== s) bad(n, 'teks tr() kosong, atau diawali / diakhiri spasi: "' + s + '"');
      const need = holes(s);
      if (need.length && !vars) bad(n, 'nilai untuk {' + need.join('}, {') + '} tidak diberikan');
      if (vars && vars.type === 'ObjectExpression' && vars.properties.every((p) => p.type === 'Property' && !p.computed)) {
        const have = vars.properties.map((p) => (p.key.type === 'Identifier' ? p.key.name : String(p.key.value)));
        for (const h of need) if (!have.includes(h)) bad(n, 'nilai untuk {' + h + '} tidak diberikan');
      }
      texts.push({ key: ctx ? '[' + args[0].value + '] ' + s : s, text: s, file, line: n.loc.start.line });
    }
    // teks bukan pengenal: hasil terjemahan tidak dibandingkan dan tidak diurai
    if (n.type === 'BinaryExpression' && COMPARE.includes(n.operator) && (calls(n.left, TRALL) || calls(n.right, TRALL))) bad(n, 'hasil terjemahan dibandingkan');
    if (n.type === 'SwitchStatement' && calls(n.discriminant, TRALL)) bad(n, 'hasil terjemahan dibandingkan');
    if (n.type === 'CallExpression' && n.callee.type === 'MemberExpression' && !n.callee.computed && PARSERS.includes(n.callee.property.name)
      && (calls(n.callee.object, TRALL) || n.arguments.some((a) => calls(a, TRALL)))) bad(n, 'hasil terjemahan dibandingkan atau diurai');
  });
  return { texts, problems };
}

// Teks tidak pernah masuk halaman sebagai HTML.
function checkSinks(file, src) {
  const problems = [];
  let writes = 0;
  const bad = (n, m) => problems.push('web/' + file + ':' + n.loc.start.line + ': ' + m);
  const fixed = (n) => (isStr(n) && (n.value === '' || SVG.test(n.value))) || (n.type === 'ConditionalExpression' && fixed(n.consequent) && fixed(n.alternate));
  walk(parse(src), (n) => {
    const prop = n.type === 'MemberExpression' ? (n.computed ? isStr(n.property) && n.property.value : n.property.name) : '';
    if (['insertAdjacentHTML', 'outerHTML', 'srcdoc', 'createContextualFragment', 'setHTMLUnsafe'].includes(prop)) bad(n, prop + ' tidak dipakai di sini');
    if (['write', 'writeln'].includes(prop) && n.object.type === 'Identifier' && n.object.name === 'document') { writes++; if (file !== 'i18n.js' || writes > 1) bad(n, 'document.write hanya untuk katalog di i18n.js'); }
    if (n.type === 'AssignmentExpression' && n.left.type === 'MemberExpression' && (n.left.property.name === 'innerHTML' || n.left.property.value === 'innerHTML')
      && !(n.operator === '=' && fixed(n.right))) bad(n, "innerHTML hanya boleh '' atau ikon <svg><use> yang tetap");
  });
  return problems;
}

// kata tugas Indonesia: tanda bahwa sebuah string adalah kalimat untuk dibaca
const ID_WORDS = /(^|[\s("“'›])(yang|tidak|belum|sudah|untuk|dari|dengan|dan|atau|ini|itu|akan|bisa|sedang|tanpa|lewat|saat|kalau|supaya|hanya|juga|lagi|dulu|sebelum|sesudah|setelah|karena|oleh|jadi|tetap|masih|gagal|semua|di|ke)(?=$|[\s.,:;!?)"”'…])/i;

// String yang dibaca orang: berisi kata tugas, dua kata berturut-turut, satu kata berhuruf besar di depan, potongan
// kalimat (kata yang menempel ke spasi di ujungnya), atau angka dengan satuannya. Satu kata berhuruf kecil tanpa spasi
// ('kemarin') tidak bisa dibedakan dari pengenal ('lain'); itu hanya ketahuan bila ada di katalog.
const readable = (s) => !/^[.#<]/.test(s) && (ID_WORDS.test(s) || /\p{L}{2,}[ ,.:]+\p{L}{2,}/u.test(s) || /^\p{Lu}\p{Ll}{2,}/u.test(s)
  || /^[\s·(,]+\p{L}{5,}|\p{L}{5,}\s+$|^\d+ \p{L}{3,}/u.test(s));

// Yang tampak seperti teks tapi bukan bahasa: tidak pernah lewat tr() (R7). Dibandingkan tanpa tanda baca di ujungnya.
const TECH = new Set([
  'use strict', 'FarGrip', 'Relay', 'https://desk.domainmu.com', 'Files', 'button, .pop', 'button, .cmenu, input, textarea',
  'Promise ditolak', // awalan laporan galat; hub mengelompokkan laporan menurut teksnya
  // nama tombol keyboard: KeyboardEvent.code / key, dan tulisan di tombolnya
  'Key', 'Digit', 'Space', 'Minus', 'Equal', 'Semicolon', 'Quote', 'Comma', 'Period', 'Slash', 'Backslash', 'Backquote', 'BracketLeft', 'BracketRight',
  'Backspace', 'Enter', 'Delete', 'CapsLock', 'Control', 'Ctrl', 'Alt', 'Shift', 'Win', 'Esc', 'Del', 'Ins', 'PrtSc', 'Num',
  // kelas CSS
  'badge', 'btn sm', 'ri-id code', 'ri-act tag-off', 'ri-act btn sm', 'set-row nest', 'set-row nest url', 'set-row nest rec', 'ico hk-edit', 'key-name muted',
]);
const TECH_RE = new RegExp([
  /^bd\.[\w.]+$/, // kunci penyimpanan
  /^(Control|Alt|Shift|Meta)(Left|Right)$/, /^Key[A-Z]$/, /^((Ctrl|Alt|Shift|Win)\+)+\w*$/,
  /^\([a-z-]+: /, /, monospace$/, /^data:/, /^[\w./-]+\.(js|css|exe)$/, // media query, font, alamat berkas
  /^, default$/, /^\nPassword: $/, // kursor CSS; teks "Salin ID dan password" yang dibaca balik oleh Go
  /^\[04:03:02\] SYSTEM LOG/, // hiasan preset privasi "Terminal"
].map((r) => r.source).join('|'));
const technical = (s) => TECH_RE.test(s) || TECH.has(s.replace(/^[^\p{L}]+|[^\p{L}]+$/gu, ''));

// String di luar tr() yang tampaknya teks antarmuka. known = kunci katalog yang Inggrisnya berbeda.
function unwrapped(file, src, known) {
  const out = [], lines = src.split('\n');
  walk(parse(src), (n, up, field, anc) => {
    const s = isStr(n) ? n.value : n.type === 'TemplateElement' ? n.value.cooked : null;
    if (!s || !(known.has(s.trim()) || (readable(s) && !technical(s)))) return;
    if (up.type === 'Property' && field === 'key') return;
    if (up.type === 'SwitchCase' && field === 'test') return;
    if (up.type === 'BinaryExpression' && COMPARE.includes(up.operator)) return;
    if (calls(up, TR) && field === 'arguments') return;
    const at = up.type === 'ConditionalExpression' ? anc[anc.length - 2] : up;
    if (at.type === 'MemberExpression' && (at.property === n || at.property === up)) return; // REASONS['koneksi failed'], REASONS[a ? 'x' : 'y']
    if (lines.slice(n.loc.start.line - 1, n.loc.end.line).some((l) => /i18n-ok\W+\w/.test(l))) return; // alasannya wajib ditulis
    out.push('web/' + file + ':' + n.loc.start.line + ': ' + JSON.stringify(s.length > 70 ? s.slice(0, 70) + '…' : s));
  });
  return out;
}

const CSS = ['style.css', 'shell.css', 'bangun.css', 'situs.css'];
// aturan CSS yang mencetak teks: [{ sel, text }]
const cssTexts = (src) => [...src.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/([^{};]+)\{([^{}]*)\}/g)]
    .map((m) => ({ sel: m[1].trim().replace(/\s+/g, ' '), text: (/(?:^|[;\s])content:\s*"((?:[^"\\]|\\.)*)"/.exec(m[2]) || [])[1] }))
    .filter((r) => r.text && /\p{L}/u.test(r.text));
// content: "teks" di CSS yang belum punya pasangan :lang(en)
function cssWithoutEnglish(file, src) {
  const rules = cssTexts(src);
  const en = new Set(rules.filter((r) => r.sel.includes(':lang(en)')).map((r) => r.sel.replace(/^(html)?:lang\(en\) /, '')));
  return rules.filter((r) => !r.sel.includes(':lang(') && !en.has(r.sel)).map((r) => 'web/' + file + ': ' + r.sel + ' menampilkan "' + r.text + '" tanpa aturan :lang(en)');
}

// ---------- glosarium ----------
function checkGlossary(g, entries) { // entries: [[kunci, terjemahan, katalog]]
  const out = [], low = (s) => s.toLowerCase();
  const terms = new Map(Object.entries(g.istilah).map(([k, v]) => [low(k), v]));
  for (const [key, v, cat] of entries) {
    if (typeof v !== 'string') continue;
    const at = 'i18n-en-' + cat + '.js: "' + key + '" ';
    if (Object.hasOwn(g.label, key)) { if (v !== g.label[key]) out.push(at + 'harus "' + g.label[key] + '", bukan "' + v + '"'); }
    else if (terms.has(low(key)) && low(v) !== low(terms.get(low(key)))) out.push(at + 'harus "' + terms.get(low(key)) + '", bukan "' + v + '"');
    for (const [id, en] of Object.entries(g.label)) {
      if (new RegExp('["“]' + id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '["”]').test(key) && !v.includes(en)) out.push(at + 'mengutip "' + id + '", jadi terjemahannya harus memuat "' + en + '"');
    }
  }
  return out;
}

// ---------- gaya ----------
// Satu gaya untuk semua teks Inggris, juga teks asli Windows di app_windows.go dan installer: bentuk pendek (can't, isn't),
// ejaan Britania, dan huruf besar hanya di awal kalimat dan nama.
const LONG = /\b([Cc]annot|([Cc]an|[Cc]ould|is|are|was|were|does|[Dd]o|did|has|have|had|will|would|should) not)\b/; // "NOT" sebagai penekanan boleh
const AMERICAN = /\b(cent(er|ered)|colou?rize|colors?|favorites?|behaviors?|gray|canceled|canceling|catalog|(minimi|maximi|recogni|synchroni|organi|initiali|authori)z\w+)\b/i;
const NAMES = /^(FarGrip|Google|Windows|WebView2|PowerShell|Administrator|Task|Manager|Registry|Editor|Command|Prompt|Terminal|Desktop|Start|Screen|Space|Tab|Alt|Ctrl|Shift|Win|Esc|Del|Delete|Enter|Backspace|Print|WhatsApp|Remote|Settings|Mbps|Tailscale|Linux|Android)$/;
function checkStyle(entries) { // entries: [[tempat, teks Inggris]]
  const out = [];
  for (const [at, v] of entries) {
    const long = LONG.exec(v), us = AMERICAN.exec(v);
    if (long) out.push(at + ': pakai bentuk pendek, bukan "' + long[0] + '": ' + v);
    if (us) out.push(at + ': ejaan Britania, bukan "' + us[0] + '": ' + v);
    // label pendek: Start session, bukan Start Session
    const words = v.split(/\s+/);
    if (words.length < 5 && !/[.:›+{"]/.test(v) && words.slice(1).some((w, i) => /^\p{Lu}\p{Ll}+$/u.test(w) && !NAMES.test(w) && /^[\p{L}']+$/u.test(words[i]))) out.push(at + ': huruf besar hanya di kata pertama: ' + v);
  }
  return out;
}
// teks Inggris di luar katalog: lt("Indonesia", "Inggris") di Go dan LangString di installer
const nativeTexts = (go, nsi) => [...go.matchAll(/\bLt\("(?:[^"\\]|\\.)*",\s*"((?:[^"\\]|\\.)*)"\)/g)].map((m) => ['app_windows.go', m[1]])
  .concat([...nsi.matchAll(/^LangString (\w+) \$\{LANG_ENGLISH\} "(.*)"$/gm)].map((m) => ['fargrip.nsi ' + m[1], m[2]]));

// ---------- isi REASONS dan PRIV di app.js ----------
// teks yang tertulis di sebuah nilai: 'teks', tr('teks'), atau trc('konteks', 'teks'); en = tabel terjemahan (boleh tanpa)
function textOf(n, en = new Map()) {
  if (isStr(n)) return n.value;
  if (!calls(n, TR)) return null;
  const [a, b] = n.arguments, ctx = n.callee.name === 'trc', src = (ctx ? b : a).value;
  const v = en.get(ctx ? '[' + a.value + '] ' + src : src);
  return typeof v === 'string' ? v : src;
}
function constOf(src, name) {
  let v = null;
  walk(parse(src), (n) => { if (n.type === 'VariableDeclarator' && n.id.name === name) v = n.init; });
  return v;
}
const reasons = (src, en) => constOf(src, 'REASONS').properties.map((p) => [p.key.name || p.key.value, textOf(p.value, en)]);

// ---------- perbandingan dengan sebuah commit ----------
// Yang dibuktikan: tiap potongan kalimat masih ada, sebanyak semula, dengan spasi yang sama di sebelah nilai yang disisipkan.
// Yang TIDAK terlihat di sini dan harus dibaca orang: nilai yang tertukar tempat ({a} dan {b}), cabang yang tertukar
// (a ? 'x' : 'y'), dan teks yang bertukar tempat di dalam halaman.

// string di satu skrip; 'a' + 'b' yang ditulis terpisah dihitung satu
function strings(src) {
  const out = [];
  const flat = (n) => (n.type === 'BinaryExpression' && n.operator === '+' ? [...flat(n.left), ...flat(n.right)] : [n]);
  walk(parse(src), (n, up) => {
    const plus = (x) => x && x.type === 'BinaryExpression' && x.operator === '+';
    if (plus(n) && !plus(up)) {
      let run = null;
      for (const x of flat(n)) { if (isStr(x)) run = (run || '') + x.value; else { if (run !== null) out.push(run); run = null; } }
      if (run !== null) out.push(run);
    } else if (isStr(n) && !plus(up)) out.push(n.value);
    else if (n.type === 'TemplateElement') out.push(n.value.cooked || '');
  });
  return out;
}
// Teks lama yang sekarang lebih jarang. times(daftar, teks) = berapa kali teks itu ada di daftar.
function lost(file, before, after, times, isNew) {
  const old = before.filter((s) => !isNew(s)), out = [];
  for (const s of new Set(old)) {
    const a = times(old, s), b = times(after, s);
    if (b < a) out.push('web/' + file + ': teks lama hilang atau berubah (' + a + ' jadi ' + b + '): "' + s + '"');
  }
  return out;
}
const inside = (list, s) => list.filter((x) => x.includes(s)).length;
const equal = (list, s) => list.filter((x) => x === s).length;
function changedInScript(file, now, base, isNew = () => false) {
  const out = [], before = strings(base);
  for (const t of checkScript(file, now).texts) {
    if (isNew(t.text)) continue;
    const parts = t.text.split(/\{[A-Za-z_]\w*\}/), last = parts.length - 1;
    parts.forEach((p, i) => {
      const at = 'web/' + file + ':' + t.line + ': ';
      if (!p) { if (i > 0 && i < last) out.push(at + 'dua {nama} menempel, periksa spasinya: "' + t.text + '"'); return; }
      // di sebelah sebuah {nama}, potongan itu harus ujung string lama: spasi yang hilang atau bertambah ikut ketahuan
      if (!before.some((b) => b.includes(p) && (i === last || b.endsWith(p)) && (i === 0 || b.startsWith(p)))) out.push(at + 'kata baru di tr(): "' + p + '"');
    });
  }
  return out.concat(lost(file, before.filter((s) => readable(s) && !technical(s)), strings(now), inside, isNew));
}
function htmlTexts(src) {
  const s = src.replace(/<!--[\s\S]*?-->/g, '').replace(/<(script|style)\b[\s\S]*?<\/\1>/g, ''), out = [];
  const add = (v) => { const t = v.replace(/\s+/g, ' ').trim(); if (/\p{L}/u.test(t)) out.push(t); };
  for (const m of s.matchAll(/>([^<]+)/g)) add(m[1]);
  for (const m of s.matchAll(new RegExp('\\s(?:' + ATTRS.join('|') + ')="([^"]*)"', 'g'))) add(m[1]);
  // uraian untuk mesin pencari: hanya di halaman umum, yang diterjemahkan server (internal/hub/halaman.go)
  if (/<html[^>]*data-katalog="situs"/.test(s)) for (const m of s.matchAll(/<meta name="description" content="([^"]*)"/g)) add(m[1]);
  return out;
}
// teks tetap di halaman yang tidak ada di katalognya; isi translate="no" tidak diterjemahkan (i18n.js)
const ENT = { nbsp: '\u00a0', lt: '<', gt: '>', quot: '"', amp: '&' };
function pageWithoutEnglish(file, src, cat) {
  const keys = new Set([...cat.keys()].map((k) => k.replace(/^\[[^\]]*\] /, '')));
  const plain = (s) => s.replace(/&#x([\da-f]+);/gi, (m, h) => String.fromCodePoint(parseInt(h, 16))).replace(/&(\w+);/g, (m, n) => ENT[n] || m);
  const own = htmlTexts(src.replace(/<!--[\s\S]*?-->/g, '').replace(/<(\w+)\b[^>]*\stranslate="no"[^>]*>[\s\S]*?<\/\1>/g, ''));
  return [...new Set(own.map(plain))].filter((t) => /\p{L}/u.test(t) && t !== 'FarGrip' && !keys.has(t)).map((t) => 'web/' + file + ': ' + t);
}
function changedInTexts(file, now, base, isNew = () => false) {
  const more = now.filter((s) => !isNew(s)), out = lost(file, base, now, equal, isNew);
  for (const s of new Set(more)) if (equal(more, s) > equal(base, s)) out.push('web/' + file + ': teks baru (' + equal(base, s) + ' jadi ' + equal(more, s) + '): "' + s + '"');
  return out;
}
const changedInPage = (file, now, base, isNew) => changedInTexts(file, htmlTexts(now), htmlTexts(base), isNew);
const cssLines = (src) => cssTexts(src).filter((r) => !r.sel.includes(':lang(')).map((r) => r.sel + ' menampilkan ' + r.text);
const changedInCSS = (file, now, base, isNew) => changedInTexts(file, cssLines(now), cssLines(base), isNew);

// ---------- halaman: urutan skrip ----------
function checkPage(file, src) {
  const out = [], head = src.slice(0, src.indexOf('</head>')), body = src.slice(src.indexOf('<body'));
  const tags = (s) => [...s.matchAll(/<script\b([^>]*)>/g)].map((m) => m[1].trim());
  const h = tags(head), i = h.findIndex((t) => /^src="theme\.js"$/.test(t));
  if (i < 0 || h[i + 1] !== 'src="i18n.js"') out.push('web/' + file + ': i18n.js harus tepat sesudah theme.js di <head>, tanpa async / defer');
  if (tags(body)[0] !== 'src="i18n-dom.js"') out.push('web/' + file + ': i18n-dom.js harus skrip pertama di <body>, tanpa async / defer');
  for (const t of [...h, ...tags(body)]) { // skrip baru tidak boleh lolos dari pemeriksaan teks hanya karena belum didaftarkan
    const f = (/src="([^"]+)"/.exec(t) || [])[1];
    if (!f || !(NO_TEXT.includes(f) || Object.values(SCOPES).flat().includes(f))) out.push('web/' + file + ': skrip "' + (f || t) + '" belum ada di SCOPES (atau NO_TEXT) di tests/i18n.test.js');
  }
  return out;
}

// ---------- web/i18n.js di luar browser ----------
function load({ stored, hint, pathname = '/', blocked = false, readyState = 'loading', catalogs = {}, commit = true, body = {}, session = new Map(), data = {}, nav = 'id-ID', kept = [] } = {}) {
  let reloads = 0;
  const timers = [], moved = [];
  const store = new Map([...kept, ...(stored === undefined ? [] : [['bd.lang', stored]])]), cls = new Set(), written = [], on = {}, scans = [];
  const documentElement = { lang: 'id', dataset: data, classList: { add: (c) => cls.add(c), remove: (c) => cls.delete(c) } };
  const document = {
    documentElement, body, readyState, write: (s) => written.push(s), addEventListener: (t, f) => { on[t] = f; },
    createTreeWalker: (r) => { scans.push(r); return { nextNode: () => null }; },
  };
  documentElement.ownerDocument = document;
  const no = () => { throw new Error('penyimpanan diblokir'); };
  const w = {
    document, location: { pathname, search: '?a=1', hash: '#b', reload: () => { reloads++; }, replace: (u) => moved.push(u) }, setTimeout: (f, ms) => timers.push([ms, f]), bdLangInit: hint, navigator: { language: nav, languages: [nav] },
    // session: isi sessionStorage; null = diblokir, 'hampa' = tidak menyimpan apa-apa
    sessionStorage: { getItem: (k) => (session ? session.get && session.has(k) ? session.get(k) : null : no()), setItem: (k, v) => (session ? session.set && session.set(k, v) : no()), removeItem: (k) => (session ? session.delete && session.delete(k) : no()) },
    localStorage: { getItem: blocked ? no : (k) => (store.has(k) ? store.get(k) : null), setItem: blocked ? no : (k, v) => store.set(k, String(v)),
      get length() { return blocked ? no() : store.size; }, key: (i) => [...store.keys()][i] },
  };
  w.window = w;
  vm.createContext(w);
  vm.runInContext(read('i18n.js'), w);
  const names = [...written.join('').matchAll(/<script src="i18n-en-(\w+)\.js"><\/script>/g)].map((m) => m[1]);
  for (const n of names) {
    const c = catalogs[n];
    if (c === null) continue; // tidak sampai
    if (n === 'host') w.bdLang.addHost('en', n, (c && c[0]) || {}, (c && c[1]) || []); else w.bdLang.add('en', n, c || {});
  }
  if (commit) w.bdLang.commit();
  return { w, cls, written, names, on, scans, store, timers, moved, reloads: () => reloads, html: documentElement };
}

module.exports = { parseCatalog, technical };

// ---------- tes ----------
function main() {
  acorn = require('internal/deps/acorn/acorn/dist/acorn');
  const argv = process.argv.slice(2), STRICT = process.env.BD_I18N_STRICT === '1';
  const g = JSON.parse(fs.readFileSync(path.join(__dirname, 'i18n-glossary.json'), 'utf8'));
  const cats = Object.fromEntries(CATALOGS.map((c) => [c, parseCatalog(c, read('i18n-en-' + c + '.js'))]));
  const scripts = Object.entries(SCOPES).flatMap(([scope, files]) => files.filter(exists).map((f) => ({ scope, file: f, src: read(f) })));
  const found = scripts.map((s) => ({ ...s, ...checkScript(s.file, s.src) }));
  const missing = found.flatMap((s) => s.texts.filter((t) => !cats[s.scope].ui.has(t.key)));

  if (argv.includes('--dump')) {
    const show = (v) => (Array.isArray(v) ? v.join(' | ') : v);
    for (const c of CATALOGS) {
      console.log('== ' + c);
      for (const [k, v] of [...cats[c].ui, ...cats[c].host, ...cats[c].patterns]) console.log(k + '\n    ' + show(v));
    }
    console.log('== belum punya versi Inggris');
    for (const t of missing) console.log(t.key + '\n    web/' + t.file + ':' + t.line);
    return;
  }
  if (argv.includes('--base')) {
    const ref = argv[argv.indexOf('--base') + 1], at = argv.indexOf('--new');
    const news = new Set(at < 0 ? [] : argv.slice(at + 1).filter((x, i, a) => !a.slice(0, i + 1).some((y) => y.startsWith('--'))));
    const git = (...a) => execFileSync('git', a, { cwd: ROOT, encoding: 'utf8', maxBuffer: 1 << 26, stdio: ['ignore', 'pipe', 'pipe'] });
    git('rev-parse', '--verify', ref + '^{commit}'); // salah tulis commit = galat, bukan "tidak ada yang berubah"
    const have = new Set(git('ls-tree', '--name-only', ref, 'web/').split('\n'));
    const baseOf = (f) => (have.has('web/' + f) ? lf(git('show', ref + ':web/' + f)) : '');
    const isNew = (t) => news.has(t), out = [];
    for (const s of scripts) out.push(...changedInScript(s.file, s.src, baseOf(s.file), isNew));
    for (const p of PAGES.filter(exists)) out.push(...changedInPage(p, read(p), baseOf(p), isNew));
    for (const c of CSS.filter(exists)) out.push(...changedInCSS(c, read(c), baseOf(c), isNew));
    const old = reasons(baseOf('app.js')).map(([k]) => k), now = reasons(read('app.js')).map(([k]) => k);
    for (const k of old) if (!now.includes(k)) out.push('web/app.js: kunci REASONS hilang: ' + k);
    for (const x of out) console.log(x);
    console.log(out.length ? 'GAGAL ' + out.length + ' teks Indonesia berbeda dari ' + ref : 'ok   teks Indonesia sama dengan ' + ref);
    process.exitCode = out.length ? 1 : 0;
    return;
  }

  let ran = 0;
  const test = (name, f) => { try { f(); ran++; console.log('ok   ' + name); } catch (e) { console.log('GAGAL ' + name + '\n  ' + (e && e.stack || e)); process.exitCode = 1; } };
  const none = (list) => assert.ok(!list.length, list.length + ' masalah:\n    ' + list.join('\n    '));
  const hits = (list, re) => assert.ok(list.some((x) => re.test(x)), 'tidak ketahuan (' + re + '): ' + JSON.stringify(list));
  // laporan yang baru mengikat di mode ketat
  const strict = (name, list) => { if (STRICT) test(name, () => none(list)); else if (list.length) console.log('peringatan: ' + name + ': ' + list.length + ' (daftarnya: BD_I18N_STRICT=1)'); };

  test('Indonesia = teks aslinya; tidak ada katalog yang diminta dan halaman tidak disentuh', () => {
    for (const o of [{}, { stored: 'id' }, { stored: 'fr' }, { stored: '"><script>' }, { blocked: true }, { stored: 'id', hint: 'en' }, { hint: 'xx' }, { nav: 'en-US', kept: [['bd.theme', 'dark']] }]) {
      const { w, written, scans, html, cls } = load(o), tag = JSON.stringify(o);
      assert.strictEqual(w.bdLang.lang, 'id', tag);
      assert.ok(!written.length && !scans.length && html.lang === 'id' && !cls.size, tag);
      assert.strictEqual(w.tr('Hapus {nama}?', { nama: 'A {x} $& B', x: 'salah' }), 'Hapus A {x} $& B?');
      assert.strictEqual(w.tr('{n} perangkat', { n: 1 }), '1 perangkat');
      assert.strictEqual(w.tr('tanpa {nilai}'), 'tanpa {nilai}');
      assert.strictEqual(w.trc('akun', 'Keluar'), 'Keluar');
      assert.strictEqual(w.trHost('unduhan gagal (HTTP 404)'), 'unduhan gagal (HTTP 404)');
      assert.strictEqual(w.bdLang.locale, 'id-ID');
      assert.strictEqual(w.bdLang.missing.size, 0);
    }
  });
  const EN = {
    html: { Keluar: 'Quit', '[akun] Keluar': 'Sign out' },
    app: { 'Hapus {nama}?': 'Delete {nama}?', '{n} perangkat': ['{n} device', '{n} devices'] },
    host: [{ 'Folder tidak ada': 'No such folder', 'kode 5': 'code 5' }, [['gagal: {rest}', 'failed: {rest}'], ['gagal: HTTP {n}', 'failed: HTTP {n}'], ['{a} ke {b} (.*)', '{b} from {a} (.*)']]],
  };
  test('halaman PC di LAN: pengunjung baru menurut bahasa browsernya, lalu tidak berubah lagi', () => {
    for (const [nav, want] of [['en-US', 'en'], ['de', 'en'], ['', 'en'], ['id', 'id'], ['in-ID', 'id'], ['ig', 'en'], ['idx', 'en']]) {
      const { store, names } = load({ nav, catalogs: EN, kept: [['lain', '1']] });
      assert.strictEqual(store.get('bd.lang'), want, nav);
      assert.strictEqual(names.length > 0, want === 'en', nav);
      assert.strictEqual(load({ nav: 'en-US', stored: store.get('bd.lang'), catalogs: EN }).names.length > 0, want === 'en', nav);
      assert.strictEqual(load({ nav, blocked: true, catalogs: EN }).names.length > 0, want === 'en', nav);
    }
    assert.ok(!load({ nav: 'en-US', hint: 'id' }).store.has('bd.lang')); // jendela aplikasi: bahasanya dari aplikasi
    assert.ok(!load({ nav: 'id-ID', data: { utama: 'en' }, catalogs: EN }).store.has('bd.lang')); // halaman umum hub: Inggris
  });
  test('Inggris: katalog, konteks, jumlah, dan sisipan apa adanya', () => {
    const { w, names, scans, html, cls } = load({ stored: 'en', catalogs: EN });
    assert.deepStrictEqual(names, ['html', 'shell', 'app', 'misc', 'host']);
    assert.ok(w.bdLang.lang === 'en' && html.lang === 'en' && w.bdLang.locale === 'en-GB' && scans.length === 1 && !cls.size);
    assert.strictEqual(w.tr('Keluar'), 'Quit');
    assert.strictEqual(w.trc('akun', 'Keluar'), 'Sign out');
    assert.strictEqual(w.tr('Hapus {nama}?', { nama: '{x} $& {nama}' }), 'Delete {x} $& {nama}?');
    assert.deepStrictEqual([0, 1, '1', 2].map((n) => w.tr('{n} perangkat', { n })), ['0 devices', '1 device', '1 device', '2 devices']);
    assert.ok(w.bdLang.has('Keluar', 'akun') && !w.bdLang.has('Masuk'));
    assert.strictEqual(w.bdLang.missing.size, 0);
    for (const k of ['constructor', '__proto__', 'toString']) { assert.strictEqual(w.tr(k), k); assert.strictEqual(w.trHost(k), k); }
    assert.strictEqual(w.tr('{toString}', {}), '{toString}');
    assert.deepStrictEqual([...w.bdLang.missing], ['constructor', '__proto__', 'toString', '{toString}']);
  });
  test('trHost: utuh, templat, galat bersarang, tidak dikenal, terlalu panjang', () => {
    const { w } = load({ stored: 'en', catalogs: EN });
    assert.strictEqual(w.trHost('Folder tidak ada'), 'No such folder');
    assert.strictEqual(w.trHost('gagal: HTTP 404'), 'failed: HTTP 404', 'templat yang lebih panjang didahulukan');
    assert.strictEqual(w.trHost('gagal: Folder tidak ada'), 'failed: No such folder');
    assert.strictEqual(w.trHost('gagal: '.repeat(3) + 'kode 5'), 'failed: '.repeat(3) + 'code 5');
    assert.strictEqual(w.trHost('gagal: '.repeat(9) + 'kode 5'), 'failed: '.repeat(7) + 'gagal: '.repeat(2) + 'kode 5', 'kedalamannya dibatasi');
    assert.strictEqual(w.trHost('A\n{b} ke $& (.*)'), '$& from A\n{b} (.*)');
    assert.strictEqual(w.trHost('A ke B (xyz)'), 'A ke B (xyz)', 'bagian tetap bukan regex');
    const long = 'gagal: ' + 'x'.repeat(994);
    assert.strictEqual(w.trHost(long), long);
    for (const v of ['belum dikenal', '', null, undefined, 7]) assert.strictEqual(w.trHost(v), v);
  });
  test('katalog host: contoh teks dari Go sampai ke bahasa Inggris', () => {
    const { w } = load({ stored: 'en', catalogs: { host: [Object.fromEntries(cats.host.host), cats.host.patterns] } });
    const late = 'FarGrip sudah versi 1.4.0, tapi layanannya belum ikut, jadi layar kunci dan jendela Administrator di PC ini belum bisa dikendalikan dari jauh. Klik "Perbarui layanan" di dasbor, atau restart PC ini.';
    const lateEn = 'FarGrip is now version 1.4.0, but its service hasn\'t been updated yet, so the lock screen and Administrator windows on this PC can\'t be controlled remotely yet. Click "Update service" on the dashboard, or restart this PC.';
    const update = (v, why) => 'Update ke versi ' + v + ' tidak berhasil, jadi FarGrip masih versi 1.3.0. Sebabnya: ' + why + '.';
    const updateEn = (v, why) => 'The update to version ' + v + ' failed, so FarGrip is still version 1.3.0. Reason: ' + why + '.';
    const net = 'unduhan gagal: Get "https://desk.domainmu.com/dl/FarGrip.exe": dial tcp: no such host. Periksa sambungan internet PC ini, lalu coba lagi';
    const netEn = 'the download failed: Get "https://desk.domainmu.com/dl/FarGrip.exe": dial tcp: no such host. Check the internet connection of this PC, then try again';
    for (const [id, en] of [
      // utuh
      ['Sesi berakhir, silakan masuk lagi', 'Your session has ended, please sign in again'],
      ['Isi laporan terlalu panjang (maksimal 20.000 karakter)', 'The report is too long (20,000 characters at most)'],
      ['Layar privasi dimatikan oleh orang di depan PC ini', 'The privacy screen was turned off by the person at the remote PC'], // host versi lama
      // dengan angka atau nama
      ['Mengunduh komponen video (ffmpeg, ±100 MB)… 45%', 'Downloading the video component (ffmpeg, about 100 MB)… 45%'],
      ['folder berisi lebih dari 20000 file', 'the folder contains more than 20000 files'],
      ['nama "Foto {rest} $&" di folder itu sudah dipakai sebuah file', 'the name "Foto {rest} $&" in that folder is already used by a file'],
      ['versi 1.3.0 tidak lebih baru dari 1.4.0', 'version 1.3.0 isn\'t newer than 1.4.0'],
      // galat di dalam galat
      ['Folder itu tidak bisa dipakai: Akses ditolak', 'That folder can\'t be used: Access denied'],
      ['Folder itu tidak bisa dipakai: mkdir Z:: The device is not ready.', 'That folder can\'t be used: mkdir Z:: The device is not ready.'],
      ['Akses ditolak. Ganti "Folder file yang diterima" di Pengaturan FarGrip di PC itu', 'Access denied. Change "Folder for received files" in the FarGrip settings on that PC'],
      ['unduh ffmpeg untuk layanan: semua sumber gagal (server membalas 404 Not Found)', 'couldn\'t download ffmpeg for the service: every source failed (the server replied 404 Not Found)'],
      ['layanan yang lama tidak berhenti: perintah berhenti diterima, tapi tidak selesai. Mulai ulang PC ini, lalu coba lagi', 'the old service didn\'t stop: it accepted the stop command but didn\'t finish. Restart this PC, then try again'],
      ['layanan sudah jalan, tapi pemiliknya tidak bisa dicatat: tidak diketahui siapa pemakai PC ini. Cara mencatatnya, di Command Prompt sebagai Administrator: "C:\\FarGrip.exe" service install -owner "NAMA-PC\\nama"',
        'the service is running, but its owner couldn\'t be recorded: it isn\'t known who uses this PC. To record the owner, run this in a Command Prompt as Administrator: "C:\\FarGrip.exe" service install -owner "PC-NAME\\name"'],
      // panel Update menyambung beberapa kalimat (updateOutcome.report)
      [update('1.4.0', net), updateEn('1.4.0', netEn)],
      [update('1.4.0', 'exe lama tidak bisa diganti: sedang dipakai program lain. Coba lagi; kalau tetap begitu, mulai ulang PC ini dulu'),
        updateEn('1.4.0', 'the old exe can\'t be replaced: in use by another program. Try again; if that doesn\'t help, restart this PC first')],
      [update('1.4.0', net) + ' Cek update ke hub juga gagal: server FarGrip tidak bisa dihubungi', updateEn('1.4.0', netEn) + ' The update check with the hub also failed: can\'t reach the FarGrip server'],
      [update('1.4.0', net) + ' Cek update ke hub juga gagal: Alamat hub tidak valid', updateEn('1.4.0', netEn) + ' The update check with the hub also failed: invalid hub address'],
      [update('1.5.0', 'exe lama tidak bisa diganti: sedang dipakai program lain. Coba lagi; kalau tetap begitu, mulai ulang PC ini dulu') + ' ' + late + ' Cek update ke hub juga gagal: balasan server tidak terbaca',
        updateEn('1.5.0', 'the old exe can\'t be replaced: in use by another program. Try again; if that doesn\'t help, restart this PC first') + ' ' + lateEn + ' The update check with the hub also failed: the server\'s reply couldn\'t be read'],
      [late, lateEn],
      [update('1.5.0', 'unduhan gagal (HTTP 404). Coba lagi nanti') + ' ' + late, updateEn('1.5.0', 'the download failed (HTTP 404). Try again later') + ' ' + lateEn],
      // tidak dikenal, dan terlalu panjang
      ['kalimat dari versi lain', 'kalimat dari versi lain'],
      ['Folder itu tidak bisa dipakai: ' + 'x'.repeat(1000), 'Folder itu tidak bisa dipakai: ' + 'x'.repeat(1000)],
    ]) assert.strictEqual(w.trHost(id), en);
    // PC dan hub versi lama menulis nama lama: tetap diterjemahkan, tanpa mengubah path di dalamnya
    const old = (s) => s.replaceAll('FarGrip', 'BebasDesk'); // nama lama
    assert.strictEqual(w.trHost(old(late)), lateEn);
    assert.strictEqual(w.trHost(old('Server FarGrip tidak bisa dihubungi')), 'Can\'t reach the FarGrip server');
    assert.strictEqual(w.trHost(old('Folder itu tidak bisa dipakai: mkdir C:\\FarGrip: The device is not ready.')),
      old('That folder can\'t be used: mkdir C:\\FarGrip: The device is not ready.'));
    assert.strictEqual(w.trHost(old('kalimat FarGrip lain')), old('kalimat FarGrip lain'));
  });
  test('Inggris semua atau tidak sama sekali, dan daftar katalog tetap per halaman', () => {
    for (const n of ['html', 'shell', 'app', 'misc', 'host']) {
      const { w, html, cls, scans } = load({ stored: 'en', catalogs: { ...EN, [n]: null } });
      assert.ok(w.bdLang.lang === 'id' && html.lang === 'id' && !cls.size && !scans.length, n);
      assert.strictEqual(w.tr('Keluar'), 'Keluar');
      assert.strictEqual(w.trHost('Folder tidak ada'), 'Folder tidak ada');
    }
    assert.deepStrictEqual(load({ stored: 'en', pathname: '/bangun' }).names, ['bangun', 'host']);
    assert.strictEqual(load({ stored: 'en', pathname: '/bangun' }).w.bdLang.lang, 'en');
    assert.deepStrictEqual(load({ stored: 'en', data: { katalog: 'situs' } }).names, ['situs']); // halaman umum hub, juga di "/"
    assert.deepStrictEqual(load({ stored: 'en', data: { katalog: 'lain' } }).names, load({ stored: 'en' }).names);
    assert.deepStrictEqual(load({ hint: 'en' }).names, ['html', 'shell', 'app', 'misc', 'host'], 'petunjuk aplikasi dipakai saat belum ada pilihan');
    // hub menandai halaman aplikasinya berbahasa utama Inggris; pilihan pengguna dan petunjuk aplikasi tetap menang
    const utama = { utama: 'en' }, app = ['html', 'shell', 'app', 'misc', 'host'];
    assert.deepStrictEqual(load({ data: utama }).names, app, 'halaman hub tanpa pilihan: Inggris');
    assert.deepStrictEqual(load({ data: utama, blocked: true }).names, app, 'halaman hub, penyimpanan diblokir: Inggris');
    assert.deepStrictEqual(load({ data: utama, stored: 'id' }).names, [], 'yang memilih Indonesia tetap Indonesia');
    assert.deepStrictEqual(load({ data: utama, hint: 'id' }).names, [], 'petunjuk aplikasi mengalahkan bahasa utama hub');
    assert.deepStrictEqual(load({ data: { utama: 'fr' } }).names, [], 'nilai yang tidak dikenal diabaikan');
    assert.strictEqual(load({ stored: 'en', readyState: 'interactive' }).w.bdLang.lang, 'id');
    // i18n-dom.js tidak pernah jalan: halaman tampil, dan bahasanya tidak bisa berganti sesudah itu
    const x = load({ stored: 'en', catalogs: EN, commit: false });
    assert.ok(x.cls.has('i18n-wait'));
    x.on.DOMContentLoaded(); x.w.bdLang.commit();
    assert.ok(!x.cls.size && x.w.bdLang.lang === 'id');
  });
  // Halaman umum hub datang sudah jadi dalam bahasa alamatnya (halaman.go): isinya tidak pernah disentuh, dan tidak pernah ditahan
  test('halaman umum hub: bahasanya menurut alamatnya, dan pilihan hanya memindahkan pembaca Indonesia', () => {
    const page = (isi, more) => load({ data: { katalog: 'situs', isi }, catalogs: { situs: { Unduh: 'Download' } }, pathname: '/download', ...more });
    for (const o of [{}, { stored: 'en' }, { stored: 'fr' }, { blocked: true }, { hint: 'id' }]) {
      const x = page('en', o), tag = JSON.stringify(o);
      assert.deepStrictEqual(x.names, ['situs'], tag);
      assert.ok(x.w.bdLang.lang === 'en' && x.w.bdLang.locale === 'en-GB' && x.w.tr('Unduh') === 'Download' && !x.scans.length && !x.cls.size && !x.moved.length, tag);
    }
    for (const o of [{}, { stored: 'id' }, { stored: 'en' }, { blocked: true }, { hint: 'en' }]) {
      const x = page('id', { ...o, pathname: '/id/download' }), tag = JSON.stringify(o);
      assert.ok(x.w.bdLang.lang === 'id' && x.w.tr('Unduh') === 'Unduh' && !x.names.length && !x.scans.length && !x.cls.size && !x.moved.length, tag);
    }
    // ke alamat Indonesianya, dan halaman Inggrisnya tidak sempat tampil; bila perpindahannya gagal, halaman itu tampil juga
    const go = page('en', { stored: 'id' });
    assert.deepStrictEqual([go.moved, go.names, go.cls.has('i18n-wait'), go.timers.length], [['/id/download?a=1#b'], [], true, 1]);
    go.timers[0][1]();
    assert.ok(!go.cls.size);
    assert.deepStrictEqual(page('en', { stored: 'id', pathname: '/' }).moved, ['/id/?a=1#b']);
    // katalog yang tidak sampai: isinya tetap Inggris. Yang tidak pernah dijawab: dimuat ulang sekali, lalu tanpa katalog
    const none = page('en', { catalogs: { situs: null } });
    assert.ok(none.w.bdLang.lang === 'en' && !none.cls.size && none.w.tr('Unduh') === 'Unduh');
    const session = new Map(), hang = page('en', { session, commit: false, body: null });
    hang.timers.forEach(([, f]) => f());
    assert.strictEqual(hang.reloads(), 1);
    const again = page('en', { session });
    assert.ok(!again.names.length && !again.timers.length && again.w.bdLang.lang === 'en' && !session.size);
    assert.deepStrictEqual(page('en', { session }).names, ['situs']);
  });
  // dasbor tidak mengirim "id" ke aplikasi saat begitu: pilihan bahasa di installer akan hilang untuk seterusnya
  test('petunjuk aplikasi yang gagal dimuat dibedakan dari pilihan pengguna', () => {
    const broken = { ...EN, misc: null }, unmet = (o) => load(o).w.bdLang.unmet;
    assert.deepStrictEqual([unmet({ hint: 'en', catalogs: broken }), unmet({ hint: 'en', catalogs: EN }), unmet({ stored: 'en', catalogs: broken }), unmet({ stored: 'id', hint: 'en' }), unmet({})],
      [true, false, false, false, false]);
  });
  test('yang dihitung katalognya, bukan berapa kali ada yang mendaftar', () => {
    const { w } = load({ stored: 'en', catalogs: { ...EN, misc: null }, commit: false });
    w.bdLang.add('en', 'app', { Keluar: 'Quit' }); w.bdLang.add('en', 'bangun', {}); w.bdLang.add('en', 'lain', {});
    w.bdLang.commit();
    assert.ok(w.bdLang.lang === 'id' && w.tr('Keluar') === 'Keluar');
  });
  test('katalog yang tidak pernah dijawab: muat ulang sekali dalam bahasa Indonesia, tidak pernah berulang', () => {
    const hang = (o) => { const x = load({ stored: 'en', commit: false, body: null, ...o }); x.timers.forEach(([ms, f]) => { assert.strictEqual(ms, 4000); f(); }); return x; };
    const session = new Map(), a = hang({ session });
    assert.ok(a.reloads() === 1 && session.size === 1);
    const b = load({ stored: 'en', session });
    assert.ok(b.w.bdLang.lang === 'id' && !b.names.length && !b.timers.length && !b.cls.size && !session.size, 'pemuatan kedua langsung Indonesia dan tandanya habis');
    assert.strictEqual(load({ stored: 'en', session }).w.bdLang.lang, 'en', 'pemuatan berikutnya mencoba lagi');
    for (const s of [null, 'hampa']) assert.strictEqual(hang({ session: s }).reloads(), 0, 'tanpa tanda yang tersimpan tidak dimuat ulang');
    const c = hang({ body: {} });
    assert.ok(!c.reloads() && !c.cls.size, 'halaman yang sudah ada cukup ditampilkan');
  });
  test('bdLang.set hanya menerima id dan en, dan melaporkan simpanan yang gagal', () => {
    const { w, store } = load();
    assert.ok(w.bdLang.set('en') && store.get('bd.lang') === 'en' && w.bdLang.lang === 'id', 'dokumen yang terbuka tidak berganti bahasa');
    assert.ok(w.bdLang.set('id') && store.get('bd.lang') === 'id');
    for (const v of ['fr', '', null, 'EN']) assert.strictEqual(w.bdLang.set(v), false);
    assert.strictEqual(load({ blocked: true }).w.bdLang.set('en'), false);
  });

  test('pemeriksa katalog mengenali tiap kesalahan', () => {
    const ui = (body) => parseCatalog('app', "// catatan\nbdLang.add('en', 'app', {\n" + body + '\n});\n').problems;
    none(ui('"a {n}": ["b {n}", "c {n}"],\n"x": "y"'));
    hits(ui('"a": "b",\n"a": "c"'), /kunci ganda/);
    hits(ui('"a": "b", "c": "d"'), /satu entri per baris/);
    hits(ui('"a": ""'), /kosong/);
    hits(ui('"a": ["b", "c"]'), /dua bentuk dan \{n\}/);
    hits(ui('"a {x}": "b"'), /tidak sama/);
    hits(ui('"a": "<b>"'), /"<"/);
    hits(ui('"__proto__": "b"'), /tidak boleh/);
    hits(ui("'a': 'b'"), /bukan JSON/);
    hits(parseCatalog('app', "bdLang.add('en', 'app', {\n});\nalert(1);").problems, /satu panggilan/);
    hits(parseCatalog('misc', "bdLang.add('en', 'app', {\n});").problems, /'misc'/);
    const host = (a, b) => parseCatalog('host', "bdLang.addHost('en', 'host', {\n" + a + '\n}, [\n' + b + '\n]);').problems;
    none(host('"a": "b"', '["x {n}", "y {n}"],\n["p {a} {b}", "q {b} {a}"]'));
    hits(host('', '["{a} {b} {c}", "{a} {b} {c}"]'), /1 atau 2/);
    hits(host('"a": "b",\n"b": "c"', ''), /sama dengan sebuah kunci/);
  });
  test('pemeriksa skrip mengenali tiap pelanggaran', () => {
    const js = (s) => checkScript('x.js', s).problems;
    none(js("tr('Halo {a}', { a: 1 }); trc('akun', 'Keluar'); toast(trHost(r.error)); const o = { tr: 1 }; o.tr = 2; list.map(trHost); tr('x {a}', v);"));
    hits(js("tr('a' + b)"), /teks langsung/); hits(js('tr(`a`)'), /teks langsung/); hits(js("trc('a')"), /teks langsung/);
    hits(js("tr('a ')"), /spasi/); hits(js("tr('a {b}')"), /\{b\}/); hits(js("tr('a {b}', { c: 1 })"), /\{b\}/);
    for (const s of ['const tr = 1', 'function f(tr) {}', 'function trc() {}', 'const { trHost } = o', 'list.map(tr)', 'let bdLang']) hits(js(s), /nama lain/);
    for (const s of ["if (t === tr('a')) x()", "tr('a').includes('b')", "[tr('a')].concat().includes(tr('a'))", "switch (trHost(a)) { case 'b': }"]) hits(js(s), /dibandingkan/);
    const sink = (s, f = 'x.js') => checkSinks(f, s);
    none(sink("a.innerHTML = ''; a.innerHTML = on ? '' : '<svg><use href=\"#i-x\"/></svg>';"));
    hits(sink("a.innerHTML = tr('a')"), /innerHTML/); hits(sink("a.innerHTML += ''"), /innerHTML/); hits(sink('a.insertAdjacentHTML(b, c)'), /insertAdjacentHTML/);
    hits(sink('document.write(a)'), /document\.write/); none(sink('document.write(a)', 'i18n.js')); hits(sink('document.write(a); document.write(b)', 'i18n.js'), /document\.write/);
    const net = (s) => unwrapped('x.js', s, new Set(['Simpan']));
    assert.strictEqual(net("toast('PC itu mati'); b.textContent = 'Simpan'; x = `gagal ${a} dan`;").length, 4);
    for (const s of ['Password dilupakan', 'Akun dihapus', 'Layanan terpasang', 'Matikan PC remote?', ' perangkat', 'mulai ', '5 menit', 'Offline']) assert.strictEqual(net('toast(' + JSON.stringify(s) + ')').length, 1, s);
    none(net("localStorage.getItem('bd.devices'); key('ControlLeft', 'Ctrl+Alt+Enter'); el('i', 'btn sm'); fail(REASONS[a ? 'koneksi failed' : 'timeout menyambung']);"));
    none(net("tr('PC itu mati'); const o = { 'PC itu mati': 1 }; if (a === 'Simpan') b(); log('Simpan'); // i18n-ok: log\n"));
  });
  test('pemeriksa gaya mengenali tiap kesalahan', () => {
    const one = (v) => checkStyle([['x', v]]);
    for (const v of ["That PC can't be reached", 'Start session', 'Open Task Manager', 'Favourite devices', 'It accepts devices, not passwords', 'Settings › General', 'Your own. Not used']) none(one(v));
    hits(one('That PC cannot be reached'), /bentuk pendek/); hits(one('It is not on'), /bentuk pendek/); hits(one('Could not save'), /bentuk pendek/);
    hits(one('Open the control center'), /Britania/); hits(one('Favorites'), /Britania/); hits(one('Maximize'), /Britania/);
    hits(one('Start Session'), /huruf besar/); hits(one('Device Details'), /huruf besar/);
    assert.deepStrictEqual(nativeTexts('messageBox(Lt("a \\"b\\"", "c %s") + x)\nLt("d",\n\t"e")', 'LangString Tx ${LANG_INDONESIAN} "f"\nLangString Tx ${LANG_ENGLISH} "g"\n').map((x) => x[1]), ['c %s', 'e', 'g']);
  });
  test('pemeriksa CSS, glosarium, urutan skrip, dan perbandingan teks mengenali tiap kesalahan', () => {
    const css = '.a::before { content: "Mati"; }\n.b::before { content: ""; }\n.c::before { content: "atau"; }\nhtml:lang(en) .c::before { content: "or"; }';
    assert.strictEqual(cssWithoutEnglish('x.css', css).length, 1);
    none(checkGlossary(g, [['Pengaturan', 'Settings', 'app'], ['PC ini', 'This PC', 'app'], ['Buka "Pusat Kontrol" dulu', 'Open "Control centre" first', 'app']]));
    hits(checkGlossary(g, [['Pengaturan', 'Options', 'app']]), /harus "Settings"/);
    hits(checkGlossary(g, [['PC ini', 'my PC', 'app']]), /harus "this PC"/);
    hits(checkGlossary(g, [['Buka "Pusat Kontrol" dulu', 'Open the menu first', 'app']]), /mengutip/);
    const page = (a, b) => checkPage('x.html', '<head><script src="theme.js"></script>' + a + '</head><body>' + b + '<script src="pake.js"></script>');
    none(page('<script src="i18n.js"></script>', '<script src="i18n-dom.js"></script>'));
    hits(page('<script src="i18n.js" defer></script>', '<script src="i18n-dom.js"></script>'), /<head>/);
    hits(page('<script src="i18n.js"></script>', ''), /<body>/);
    hits(page('<script src="i18n.js"></script>', '<script src="i18n-dom.js"></script><script src="baru.js"></script>'), /"baru\.js" belum ada di SCOPES/);
    const base = "toast('Hapus ' + a + ' dari daftar?'); toast('Password salah');";
    none(changedInScript('x.js', "toast(tr('Hapus {a} dari daftar?', { a })); toast(tr('Password salah'));", base));
    hits(changedInScript('x.js', "toast(tr('Hapus {a} dari daftar?', { a })); toast(tr('Password keliru'));", base), /kata baru.*keliru/);
    hits(changedInScript('x.js', "toast(tr('Hapus {a} dari daftar?', { a })); toast('Password keliru');", base), /hilang.*salah/);
    hits(changedInPage('x.html', '<b title="A">Simpan</b>', '<b title="A">Batal</b>'), /baru.*Simpan/);
    const words = new Map([['Hapus & tutup', 'Delete and close'], ['[akun] Keluar', 'Sign out']]);
    none(pageWithoutEnglish('x.html', '<b title="Keluar">Hapus &amp;\n  tutup</b><i class="x" translate="no">Bahasa <b>ini</b></i>', words));
    hits(pageWithoutEnglish('x.html', '<b title="Batal">Keluar</b>', words), /Batal/); hits(pageWithoutEnglish('x.html', '<b>Simpan</b>', words), /Simpan/);
    // spasi yang hilang di sebelah nilai, juga bila potongannya ada di dalam kalimat lain
    const two = "a('Sambungkan ke ' + n); b('Sambungkan ke PC itu'); c(n + ' dan ' + m);";
    none(changedInScript('x.js', "a(tr('Sambungkan ke {n}', { n })); b(tr('Sambungkan ke PC itu')); c(tr('{n} dan {m}', { n, m }));", two));
    hits(changedInScript('x.js', "a(tr('Sambungkan ke{n}', { n })); b(tr('Sambungkan ke PC itu'));", two), /kata baru.*"Sambungkan ke"/);
    hits(changedInScript('x.js', "a(n); b(tr('Sambungkan ke PC itu'));", two), /2 jadi 1.*"Sambungkan ke "/);
    hits(changedInScript('x.js', "c(tr('{n}{m}', { n, m }));", two), /menempel/);
    hits(changedInPage('x.html', '<b>Batal</b><b>Tutup</b><b>Tutup</b>', '<b>Batal</b><b>Batal</b><b>Tutup</b>'), /2 jadi 1.*Batal/);
    hits(changedInCSS('x.css', css.replace('Mati', 'Padam'), css), /hilang.*Mati/);
    none(changedInCSS('x.css', css + '\n:lang(en) .a::before { content: "Off"; }', css));
  });

  test('katalog: bentuk, kunci, dan {nama}', () => none(CATALOGS.flatMap((c) => cats[c].problems)));
  test('tr / trc / trHost dipakai sesuai aturan', () => none(found.flatMap((s) => s.problems)));
  test('teks tidak masuk halaman sebagai HTML', () => none(fs.readdirSync(WEB).filter((f) => f.endsWith('.js')).flatMap((f) => checkSinks(f, read(f)))));
  test('tiap entri katalog skrip masih dipakai', () => none(Object.keys(SCOPES).flatMap((c) => {
    const used = new Set(found.filter((s) => s.scope === c).flatMap((s) => s.texts.map((t) => t.key)));
    for (const p of PAGES.filter((x) => PAGE_CAT[x] === c && exists(x))) for (const t of htmlTexts(read(p))) used.add(t); // teks tetap halamannya sendiri
    return [...cats[c].ui.keys()].filter((k) => !used.has(k)).map((k) => 'i18n-en-' + c + '.js: ' + k);
  })));
  test('halaman memuat i18n.js dan i18n-dom.js di tempatnya, dan semua skripnya diperiksa', () => {
    none(PAGES.filter(exists).flatMap((p) => checkPage(p, read(p))));
    none(fs.readdirSync(WEB).filter((f) => f.endsWith('.html') && !PAGES.concat(ID_PAGES).includes(f)).map((f) => 'web/' + f + ' belum ada di PAGES'));
  });
  test('REASONS: tiap kalimat berbeda, juga dalam bahasa Inggris; batas panjang teks layar privasi', () => {
    const src = read('app.js');
    for (const en of [undefined, cats.app.ui]) {
      const list = reasons(src, en), seen = new Map();
      assert.ok(list.length > 30 && list.every(([, t]) => t), 'isi REASONS tidak terbaca');
      for (const [k, t] of list) { assert.ok(!seen.has(t), k + ' dan ' + seen.get(t) + ' sama: ' + t); seen.set(t, k); }
    }
    const presets = constOf(src, 'PRIV').elements;
    assert.ok(presets.length > 5, 'isi PRIV tidak terbaca');
    for (const p of presets) for (const x of p.properties) { // batas gambar di PC itu: overlay_windows.go
      const max = { title: 120, sub: 400 }[x.key.name], t = max && textOf(x.value, cats.app.ui);
      if (t) assert.ok([...t].length <= max, 'lebih dari ' + max + ' huruf: ' + t);
    }
  });

  strict('teks tr() belum punya versi Inggris', missing.map((t) => 'web/' + t.file + ':' + t.line + ': ' + t.key));
  strict('teks tetap di halaman belum punya versi Inggris', PAGES.filter(exists).flatMap((p) => pageWithoutEnglish(p, read(p), cats[PAGE_CAT[p]].ui)));
  const all = CATALOGS.flatMap((c) => [...cats[c].ui, ...cats[c].host].map(([k, v]) => [k, v, c]));
  const first = new Map(), clash = [];
  for (const [k, v, c] of all) {
    if (!first.has(k)) first.set(k, [v, c]);
    else if (JSON.stringify(first.get(k)[0]) !== JSON.stringify(v)) clash.push('"' + k + '": ' + first.get(k).join(' di ') + ', ' + v + ' di ' + c);
  }
  strict('satu teks Indonesia, satu teks Inggris di semua katalog', clash);
  strict('istilah mengikuti tests/i18n-glossary.json', checkGlossary(g, all));
  const root = (f) => lf(fs.readFileSync(path.join(ROOT, f), 'utf8')), native = nativeTexts(goFile('app_windows.go') + goFile('pick_windows.go'), root('installer/fargrip.nsi'));
  assert.ok(native.length > 20, 'teks Inggris di app_windows.go dan installer tidak terbaca: ' + native.length);
  strict('gaya bahasa Inggris', checkStyle(all.concat(cats.host.patterns.map(([k, v]) => [k, v, 'host'])).flatMap(([, v, c]) => [].concat(v).map((x) => ['i18n-en-' + c + '.js', x])).concat(native)));
  const known = new Set(all.filter(([k, v]) => k !== v).map(([k]) => k.replace(/^\[[^\]]*\] /, '')));
  strict('teks di skrip belum lewat tr()', scripts.flatMap((s) => unwrapped(s.file, s.src, known)));
  strict('teks yang dicetak CSS tanpa :lang(en)', CSS.filter(exists).flatMap((f) => cssWithoutEnglish(f, read(f))));
  if (!process.exitCode) console.log(ran + ' tes lulus');
}

if (require.main === module) {
  if (process.execArgv.includes('--expose-internals')) main();
  else process.exitCode = spawnSync(process.execPath, ['--expose-internals', __filename, ...process.argv.slice(2)], { stdio: 'inherit' }).status ?? 1;
}
