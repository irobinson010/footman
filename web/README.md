# web

The settings page: plain HTML, CSS and JavaScript in `static/`, embedded into the binary with `go:embed` (see `embed.go`) and served by `internal/webui` on 127.0.0.1 only (ADR-0014, ADR-0072). No framework, no build step, no network requests to anything but the daemon.

- `index.html` is the page shell, `app.css` the colour themes (Match system, Daylight, Midnight, Ember, Purple Fog, Meadow; picked from the header and kept in the browser), and `app.js` the pages (Status, Plugins, Permissions, Settings, Action log).
- `qr.js` draws the Signal link code from the setup step's text output.
- Everything shown from outside Footman (plugin descriptions, the action log) is put in the page with `textContent`, never `innerHTML`, and the page's Content-Security-Policy allows only these files.
