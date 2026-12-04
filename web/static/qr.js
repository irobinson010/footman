// Draws the Signal link code from a setup step's text output. The plugin
// prints the code for a terminal: two rows of modules per line, each cell a
// half block "▀" in explicit black and white (ANSI 256-colour codes 0 and
// 15). This turns those lines back into a canvas that a phone can scan, and
// shows the rest of the output as plain text with the colour codes removed.
'use strict';

(function (root) {
  const CELL = /\x1b\[38;5;(\d+);48;5;(\d+)m▀/g;
  const ANSI = /\x1b\[[0-9;]*[A-Za-z]/g;

  // parseQRLine returns the module rows (top, bottom) of one output line, or
  // null when the line is not part of a code. A dark module is true.
  function parseQRLine(line) {
    const top = [];
    const bottom = [];
    CELL.lastIndex = 0;
    let m;
    while ((m = CELL.exec(line)) !== null) {
      top.push(m[1] === '0');
      bottom.push(m[2] === '0');
    }
    // A code line is mostly cells; one stray match in text is not a code.
    if (top.length < 8) return null;
    return [top, bottom];
  }

  // split turns output text into parts: {text} for plain lines and {qr} for a
  // run of code lines, a matrix of rows of booleans.
  function split(text) {
    const parts = [];
    let plain = [];
    let rows = null;
    const flushPlain = () => {
      if (plain.length) parts.push({ text: plain.join('\n') });
      plain = [];
    };
    const flushQR = () => {
      if (rows) parts.push({ qr: rows });
      rows = null;
    };
    for (const line of String(text).split('\n')) {
      const q = parseQRLine(line);
      if (q) {
        flushPlain();
        rows = rows || [];
        rows.push(q[0], q[1]);
      } else {
        flushQR();
        plain.push(line.replace(ANSI, ''));
      }
    }
    flushQR();
    flushPlain();
    return parts;
  }

  // draw paints a matrix on a canvas, one square per module.
  function draw(rows) {
    const px = 4;
    const w = Math.max(...rows.map((r) => r.length));
    const c = document.createElement('canvas');
    c.className = 'qr';
    c.width = w * px;
    c.height = rows.length * px;
    c.setAttribute('role', 'img');
    c.setAttribute('aria-label', 'QR code to scan with your phone');
    const g = c.getContext('2d');
    g.fillStyle = '#fff';
    g.fillRect(0, 0, c.width, c.height);
    g.fillStyle = '#000';
    rows.forEach((r, y) => r.forEach((dark, x) => {
      if (dark) g.fillRect(x * px, y * px, px, px);
    }));
    return c;
  }

  // render fills el with the output: text in <pre>, codes as canvases.
  function render(el, text) {
    el.replaceChildren();
    for (const p of split(text)) {
      if (p.qr) {
        el.appendChild(draw(p.qr));
      } else if (p.text.trim() !== '') {
        const pre = document.createElement('pre');
        pre.textContent = p.text;
        el.appendChild(pre);
      }
    }
  }

  const api = { parseQRLine, split, render };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.FootmanQR = api;
})(typeof window !== 'undefined' ? window : globalThis);
