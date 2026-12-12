The image build puts the LiveKit browser client here as
`livekit-client.umd.js`, from the `livekit-client` version pinned in
`package.json` and `package-lock.json` (see the Dockerfile). It isn't
committed; a plain `go build` serves the pages without it.
