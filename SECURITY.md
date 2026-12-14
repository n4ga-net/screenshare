# Security policy

screenshare is meant to face the internet, so security reports are welcome.
The README's [Security model](README.md#security-model) describes what the
app defends against and what it deliberately doesn't.

This is a hobby project, free to use and provided as is (see
[LICENSE](LICENSE)): there's no guarantee of fixes, maintenance or support.

## Supported versions

Only the latest release (and `main`) gets security fixes, when they come.
Please check that the problem still happens there before reporting it.

## Reporting a vulnerability

Please don't open a public issue or pull request. Report it privately
through GitHub instead: on the repository's **Security** tab, choose
**Report a vulnerability** (or go straight to
<https://github.com/n4ga-net/screenshare/security/advisories/new>).

Include what you can of:

- the version or commit, and how it's deployed (reverse proxy, Cloudflare,
  LiveKit version and config);
- the steps to reproduce it, and what an attacker gains;
- whether it needs admin access, a session link, or nothing at all.

I'll follow up on a best-effort basis, aiming for within a week. Once a
fix is released, the advisory is published, crediting you unless you'd
rather not be named.

## In scope

- The public port: the join page, `/api/join` and the `/rtc` forwarding.
- Ways around end-to-end encryption, session expiry, participant limits,
  rate limits or token grants.
- The admin port, assuming it isn't exposed publicly.
- The container image.

## Out of scope

- Bugs in LiveKit itself: report those to
  [LiveKit](https://github.com/livekit/livekit/security).
- Anything that needs read access to `state.json` or the secret files; the
  README already covers what that allows.
- Deployments that expose the admin port publicly or trust the wrong
  proxies.
- Denial of service by volume.
