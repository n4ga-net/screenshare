# screenshare

Screen-sharing sessions on a [LiveKit](https://livekit.io) server. The admin
creates a session with an expiry (4 hours by default) and a limit on how
many people can be in it, and hands out its link or QR code. Everyone who
opens the link enters a name, joins the same room, sees every shared
screen, and can share their own screen (with tab or system audio where
the browser offers it). The bottom bar lists everyone who has joined, with a
dot on whoever is sharing. A "Share sound" box sets whether sound goes with a
share and turns it off and on mid-share. Each screen says whether it has
sound, and each viewer can mute it for themselves. Sound comes only from a
Chrome or Edge tab, or the entire screen on Windows and ChromeOS; Firefox and
Safari can't share sound, so the box is greyed out there. When none comes
through, the page explains why. On a Mac the browser needs the Screen & System
Audio Recording permission, and the page points there when sharing is refused. There is no camera, microphone or
chat. When the
session expires or the admin ends it, everyone still in it is
disconnected and the link stops working.

It's a hobby project, free to use under the [MIT licence](LICENSE) and
provided as is, with no guarantee of maintenance or support. To report a
security problem, see [SECURITY.md](SECURITY.md).

It's one Go binary whose only third-party Go dependency is
[`rsc.io/qr`](https://pkg.go.dev/rsc.io/qr) (the QR code). Access tokens
are signed with the standard library. The browser side is
[`livekit-client`](https://www.npmjs.com/package/livekit-client), pinned in
`package-lock.json` and copied into the image at build time. It ships as a
`scratch` image (`ghcr.io/n4ga-net/screenshare`). The look is neutral; a
site's logo, icons and colours are provided at run time (see
[Branding](#branding)).

## How it works

- **Public port (8080):** the join page, `POST /api/join`, and LiveKit's
  signalling. A link looks like `https://screenshare.example.com/#<code>`:
  the code is in the fragment, which browsers never send, so it stays out
  of proxy and access logs. The page reads it, removes it from the address
  bar, and keeps it in `sessionStorage` so a reload rejoins. `/api/join`
  takes the code and a display name, creates the LiveKit room if it isn't
  there, and returns a LiveKit access token. The page then opens LiveKit's
  signalling WebSocket on its own origin (`/rtc`), which the app forwards
  to LiveKit; nothing else is forwarded.
- **Media:** the screens themselves (WebRTC) go between the browsers and
  LiveKit directly, on LiveKit's UDP port (with its TCP port as a
  fallback), not through this app or any HTTP proxy. WebRTC always
  encrypts them on the way (DTLS-SRTP), but LiveKit can read what it
  relays unless the session is end-to-end encrypted.
- **End-to-end encryption (on by default):** an encrypted session has a
  second random value, its key (26 characters, 130 bits), and its link is
  `https://screenshare.example.com/#<code>.<key>`. The page sends only the
  code to `/api/join` and derives the media key from the key with
  LiveKit's client (AES-GCM, in a worker at `/livekit-e2ee-worker.js`), so
  LiveKit, proxies and Cloudflare only ever see ciphertext. Joining needs
  the full link, the QR code, or the code and key typed in; the code alone
  is refused with an explanation. Browsers without encoded-transform
  support (anything older than Chrome/Edge 86, Safari 15.4 or Firefox 117)
  are told to update. The admin can untick it per session.
- **Admin port (8081):** sign in with the admin username and password,
  create sessions (how long, max people, end-to-end encrypted or not;
  each goes by its unique ID),
  show an open session's link, QR code and code again, see who is in
  each open session and who is sharing, end a session early, and remove
  ended sessions from the history, one at a time or all at once. The session ends
  after an hour without activity, 12 hours at most, on signing out, or
  when the app restarts. It needs HTTPS in front (the cookie is `__Host-`
  and `Secure`).
- **State:** `state.json` in the data directory (mode 0600) holds the
  sessions and their codes, so the admin page can show them again;
  joins look a code up by its SHA-256 hash. A janitor deletes the LiveKit room of every
  session that has ended (retrying if LiveKit is down) and forgets records
  30 days after they end.

## Security model

The public port is meant to face the internet; the admin port is not.

| Threat | Defence |
|---|---|
| Guessing a code | 16 characters of Crockford base32 (80 random bits). Wrong codes are limited to 10 per 15 minutes per client IP (per /64 for IPv6); more than 300 wrong codes in 15 minutes across all clients is logged once as a warning. There's deliberately no global lockout, which anyone could trigger. |
| Stolen `state.json` | It holds the codes in plain text (so the admin page can show them again), readable only by the app (mode 0600) on its own volume. A stolen copy opens only sessions still open, for at most `SCREENSHARE_MAX_TTL`; "End now" shuts one out at once. Sessions made before 0.4.0 kept only the hash. |
| Using a link after the session | Every join checks the session is still open. The token expires when the session does, and the janitor (or "End now") deletes the room, which disconnects everyone. LiveKit's `room.auto_create` must be off, so an old token can't recreate the room. |
| What a token allows | One room; subscribe to everything; publish only `screen_share` and `screen_share_audio` (no camera, microphone or data messages); no metadata changes and no room admin rights. Each join gets a random identity. |
| LiveKit's admin API | Only `/rtc` (signalling) is forwarded from the public port. LiveKit's `/twirp` room API is called by the app over the cluster network and is never exposed. Cookies aren't forwarded, and LiveKit gets the client address the app resolved, not a header the client sent. |
| Display names | Control and invisible formatting characters (e.g. right-to-left override) are removed and names are capped at 40 characters. The page only ever sets `textContent`; the admin page uses `html/template`. |
| Reading the screens on the server | End-to-end encrypted sessions (the default) encrypt every frame in the browser with a key that is only in the link's fragment and the admin page: it's never sent over the public port or to LiveKit, so LiveKit, its host's network and any proxy see ciphertext. The app keeps the key in `state.json` next to the code so the admin page can show the link again; someone who can read that file could decrypt captured media for sessions still open. Unencrypted sessions are still encrypted on the wire (DTLS-SRTP) but readable by LiveKit. |
| A leaked link | Anyone with it can join until the session ends, so keep sessions short and end them when done. Rooms have a participant limit, and joins per session are rate limited (30 at once, then 1 a second) so a leaked link can't hammer LiveKit. |
| CSRF and clickjacking | `POST /api/join` needs a JSON body and passes Go's `CrossOriginProtection`; admin forms pass it too. Pages send a strict CSP (scripts, styles and connections to this origin only, no inline), `frame-ancestors 'none'` and `X-Frame-Options: DENY`. `Permissions-Policy` allows only display capture, fullscreen and autoplay on the public page, and denies camera and microphone. |
| Forged client IPs | `X-Forwarded-For` and `CF-Connecting-IP` are only believed when they arrive through the configured proxies. |
| Admin access | A separate port that's never routed publicly. A password of at least 16 characters (compared in constant time) and its own failure limit (10 per 15 minutes per address). |

The image is `scratch` with only the binary, runs as UID 65532 and works with
a read-only root filesystem.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `SCREENSHARE_LIVEKIT_URL` | (required) | LiveKit's HTTP port as the app reaches it, e.g. `http://livekit.screenshare.svc:7880`. |
| `SCREENSHARE_LIVEKIT_API_KEY` | (required) | The API key LiveKit knows. |
| `SCREENSHARE_LIVEKIT_API_SECRET_FILE` | (required) | File holding its secret (at least 32 characters, as LiveKit requires). |
| `SCREENSHARE_ADMIN_PASSWORD_FILE` | (required) | File holding the admin password (at least 16 characters). |
| `SCREENSHARE_ADMIN_USER` | `admin` | Admin username. |
| `SCREENSHARE_PUBLIC_URL` | (none) | Where people open the join page, e.g. `https://screenshare.example.com`. The admin page builds links and QR codes from it; without it, sessions get only a code. |
| `SCREENSHARE_DEFAULT_TTL` / `SCREENSHARE_MAX_TTL` | `4h` / `168h` | Default and longest session length. |
| `SCREENSHARE_DEFAULT_PARTICIPANTS` / `SCREENSHARE_MAX_PARTICIPANTS` | `10` / `25` | Default and highest "max people" (at most 100). |
| `SCREENSHARE_TRUSTED_PROXIES` | (none) | IPs/CIDRs of reverse proxies whose `X-Forwarded-For` is believed. |
| `SCREENSHARE_CLOUDFLARE_IPS` | (none) | Cloudflare's ranges; behind them, `CF-Connecting-IP` names the client. |
| `SCREENSHARE_BRANDING_DIR` | (none) | See [Branding](#branding). |
| `SCREENSHARE_SITE_NAME` | (none) | Shown on the pages and in titles. |
| `SCREENSHARE_DATA_DIR` | `/data` | Where `state.json` lives. |
| `SCREENSHARE_PUBLIC_ADDR` / `SCREENSHARE_ADMIN_ADDR` | `:8080` / `:8081` | Listen addresses. |

LiveKit needs `room.auto_create: false`, the same API key and secret, and
its media ports (`rtc.udp_port`, `rtc.tcp_port`) reachable by every viewer
at the address it advertises (`rtc.node_ip`, or `rtc.use_external_ip`).

In a session, the shared screens fill the page above a bar with the logo,
the session's name and end time, a live thumbnail of every shared screen,
and the share and leave buttons. Clicking a thumbnail (or a screen) shows
that screen alone; clicking it again shows them all. A screen shown only
as a thumbnail gets a low-resolution layer.

Screens are captured at their own resolution, up to 3840×2160 (4K), at up
to 30 frames a second, and the full-size layer is capped at 12 Mbit/s
(`SCREEN_MAX` in `web/public/app.js`). The sharer picks what to share in
the browser's own picker (a whole screen, a window, or in Chrome and Edge a
tab) and can switch without stopping; whatever it is, it's sent at its own
size within that limit. The sharer's browser encodes it; under load it
keeps the resolution and drops frames, so text stays sharp. LiveKit adds
lower simulcast layers, and with adaptive streaming each viewer gets the
layer that fits their tile and connection: full screen gets the full
resolution. LiveKit only forwards packets (it never decodes or re-encodes
video, so it needs no GPU), but it sends each screen once per viewer, so
the server's upload bandwidth grows with the number of viewers. A busy 4K
screen can use up to 12 Mbit/s per viewer; a mostly still one far less.

## Branding

`SCREENSHARE_BRANDING_DIR` may hold `logo.png`, `favicon.png`,
`apple-touch-icon.png` and `theme.css`; anything else is ignored. They're
read once at start and served under `/branding/` on both ports. `theme.css`
loads after the built-in styles and can override the CSS variables in
`web/public/app.css` (the same ones filedrop uses, so one theme fits both).
The QR code puts the square icon (or the logo) in its middle when the link
is short enough. `--qr-fg` (modules) and `--qr-bg` (background) in
`theme.css` colour it on the page; set as plain hex colours (`#rgb` or
`#rrggbb`, not inside `@media`) they also colour the PNG download, which is
otherwise black on white. Light modules on a dark background don't scan in
every reader.

## Licence

MIT, see [LICENSE](LICENSE).

The image also ships other people's code: Go's standard library and
runtime, the Go modules compiled in (`rsc.io/qr`), and the LiveKit browser
client with the packages it bundles (Apache-2.0, MIT, BSD-3-Clause and
0BSD). Their licence texts are in the image at
`/licenses/THIRD_PARTY_NOTICES.txt`, and the join page serves them at
`/third-party-notices.txt`, since every visitor's browser gets the client.
The image build generates the file (`scripts/go-notices.sh`,
`scripts/npm-notices.mjs`) and fails if a dependency has no licence text;
`licenses/npm/` holds texts for packages that don't ship one. A plain
`go build` serves a placeholder.

## Development

```sh
go test -race ./...
docker build -t screenshare .
```

A plain `go build` has no LiveKit client in `web/vendor/`; the pages load,
but joining needs the image build (or copy
`node_modules/livekit-client/dist/livekit-client.umd.js` there after
`npm ci`).

Publishing a GitHub release with a new tag like `v0.1.0` (for example
`gh release create v0.1.0 --generate-notes`) tests, builds and publishes
`ghcr.io/n4ga-net/screenshare:0.1.0`; pushing a tag without a release
publishes nothing.
