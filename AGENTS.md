# Notes for agents

## The wiki's versions are bumped by hand

The [wiki](https://github.com/n4ga-net/screenshare/wiki) has Docker and
Docker Compose examples that pin image versions:

- `ghcr.io/n4ga-net/screenshare:<version>`
- `livekit/livekit-server:<version>`

The wiki is a separate git repository
(`https://github.com/n4ga-net/screenshare.wiki.git`). Renovate doesn't
see it and nothing here updates it, so these pins go stale unless someone
bumps them.

When a change publishes a new screenshare release, or moves to a LiveKit
version the examples should use, also:

1. Clone the wiki repository and update every pinned tag (`grep -rn
   'screenshare:\|livekit-server:' *.md`), including the "Tested with"
   line on the Docker Compose page.
2. Check that the examples still work with the new versions, or say that
   you haven't.
3. Push to the wiki's default branch (it has no pull requests), or tell
   the user it still needs doing.

Likewise, if a change renames or adds a `SCREENSHARE_*` setting, changes
the ports, or changes what LiveKit needs, update the wiki pages that show
it.
