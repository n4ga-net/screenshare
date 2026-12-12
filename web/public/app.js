"use strict";

// The join page. The code arrives in the link's fragment (never sent to a
// server), is kept in sessionStorage so a reload rejoins, and is swapped at
// /api/join for a LiveKit token. LiveKit's signalling runs on this same
// origin (/rtc), and the media goes to LiveKit directly.

(() => {
  const LK = window.LivekitClient;
  const { Room, RoomEvent, Track, DisconnectReason } = LK || {};
  // Shared screens: native resolution up to 4K, 30 frames a second, at most
  // 12 Mbit/s for the full-size layer.
  const SCREEN_MAX = { width: 3840, height: 2160, fps: 30, bitrate: 12000000 };
  const $ = (id) => document.getElementById(id);
  const CODE_KEY = "screenshare-code";
  const NAME_KEY = "screenshare-name";

  const canShare = !!(navigator.mediaDevices && navigator.mediaDevices.getDisplayMedia);
  let room = null;
  let leaving = false;
  let endsTimer = null;
  let expiresAt = null;
  let focusedKey = null; // the share shown big, or null for all of them

  // ---- Lobby ----------------------------------------------------------

  function storedCode() {
    try { return sessionStorage.getItem(CODE_KEY) || ""; } catch (e) { return ""; }
  }
  function storeCode(code) {
    try { code ? sessionStorage.setItem(CODE_KEY, code) : sessionStorage.removeItem(CODE_KEY); } catch (e) { /* private mode */ }
  }
  function storedName() {
    try { return localStorage.getItem(NAME_KEY) || ""; } catch (e) { return ""; }
  }
  function storeName(name) {
    try { localStorage.setItem(NAME_KEY, name); } catch (e) { /* private mode */ }
  }

  function showLobby(step, error) {
    $("room").hidden = true;
    $("lobby").hidden = false;
    $("code-step").hidden = step !== "code";
    $("name-step").hidden = step !== "name";
    $("lobby-error").textContent = error || "";
    const field = step === "code" ? $("code") : $("name");
    if (step === "name" && !field.value) field.value = storedName();
    field.focus();
  }

  function init() {
    if (!LK) {
      showLobby("code", "This page couldn't load its screen-sharing library. Reload to try again.");
      return;
    }
    // A code in the link wins over one from an earlier visit; take it out
    // of the address bar so it isn't left in history or copied along.
    const fromLink = decodeURIComponent(location.hash.slice(1)).trim();
    if (fromLink) {
      storeCode(fromLink);
      history.replaceState(null, "", location.pathname + location.search);
    }
    showLobby(storedCode() ? "name" : "code");
  }

  $("code-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const code = $("code").value.trim();
    if (!code) return;
    storeCode(code);
    showLobby("name");
  });

  $("other-code").addEventListener("click", () => {
    storeCode("");
    $("code").value = "";
    showLobby("code");
  });

  $("name-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = $("name").value.trim();
    if (!name) return;
    storeName(name);
    $("join").disabled = true;
    $("lobby-error").textContent = "";
    try {
      await join(storedCode(), name);
    } finally {
      $("join").disabled = false;
    }
  });

  async function join(code, name) {
    let res, body;
    try {
      res = await fetch("/api/join", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ code, name }),
      });
      body = await res.json().catch(() => ({}));
    } catch (e) {
      showLobby("name", "Couldn't reach the server. Check your connection and try again.");
      return;
    }
    if (!res.ok) {
      const msg = body.error || "Couldn't join (HTTP " + res.status + ").";
      if (res.status === 401 || res.status === 410) {
        storeCode("");
        showLobby("code", msg);
      } else {
        showLobby("name", msg);
      }
      return;
    }
    await enterRoom(body);
  }

  // ---- Room -----------------------------------------------------------

  async function enterRoom(info) {
    room = new Room({ adaptiveStream: true, dynacast: true });
    leaving = false;
    room
      .on(RoomEvent.TrackSubscribed, onTrackSubscribed)
      .on(RoomEvent.TrackUnsubscribed, onTrackUnsubscribed)
      .on(RoomEvent.LocalTrackPublished, onLocalPublished)
      .on(RoomEvent.LocalTrackUnpublished, onLocalUnpublished)
      .on(RoomEvent.ParticipantConnected, renderPeople)
      .on(RoomEvent.ParticipantDisconnected, (p) => { removeTile(p.identity); renderPeople(); })
      .on(RoomEvent.ParticipantNameChanged, renderPeople)
      .on(RoomEvent.TrackPublished, renderPeople)
      .on(RoomEvent.TrackUnpublished, renderPeople)
      .on(RoomEvent.AudioPlaybackStatusChanged, updateAudioButton)
      .on(RoomEvent.Reconnecting, () => notice("Connection lost. Reconnecting…"))
      .on(RoomEvent.Reconnected, () => notice(""))
      .on(RoomEvent.Disconnected, onDisconnected);

    const url = (location.protocol === "https:" ? "wss://" : "ws://") + location.host;
    try {
      await room.connect(url, info.token);
    } catch (e) {
      room = null;
      const full = /full|max(imum)? participants/i.test(String(e && e.message));
      showLobby("name", full
        ? "The session is full."
        : "Couldn't connect to the session. Try again in a moment.");
      return;
    }

    $("lobby").hidden = true;
    $("room").hidden = false;
    $("room-label").textContent = info.label;
    document.title = info.label + " · ScreenShare";
    expiresAt = new Date(info.expiresAt);
    updateEnds();
    endsTimer = setInterval(updateEnds, 30000);
    $("share").hidden = !canShare;
    if (!canShare) notice("This browser can't share its screen, but you can watch the others.");
    updateShareButton();
    renderPeople();
    updateAudioButton();
    // Screens already being shared arrive as TrackSubscribed events.
  }

  function onTrackSubscribed(track, pub, participant) {
    if (track.source === Track.Source.ScreenShare) {
      const tile = ensureTile(participant.identity, participant.name || participant.identity, false);
      const old = tile.querySelector("video");
      const video = track.attach();
      video.playsInline = true;
      video.muted = true; // the sound comes from the audio track
      if (old) old.replaceWith(video); else tile.prepend(video);
      setThumbVideo(participant.identity, participant.name || participant.identity, track.attach());
    } else if (track.source === Track.Source.ScreenShareAudio) {
      const tile = ensureTile(participant.identity, participant.name || participant.identity, false);
      const audio = track.attach();
      audio.dataset.audio = "1";
      audio.hidden = true;
      tile.append(audio);
      tile.querySelector(".mute").hidden = false;
      applyMute(tile);
    }
    renderPeople();
  }

  function onTrackUnsubscribed(track, pub, participant) {
    track.detach().forEach((el) => el.remove());
    const tile = findTile(participant.identity);
    if (!tile) return;
    if (track.source === Track.Source.ScreenShare) {
      removeTile(participant.identity);
    } else if (track.source === Track.Source.ScreenShareAudio) {
      tile.querySelector(".mute").hidden = true;
    }
    renderPeople();
  }

  function onLocalPublished(pub) {
    if (pub.source === Track.Source.ScreenShare && pub.track) {
      const tile = ensureTile("local", "You", true);
      const video = pub.track.attach();
      video.playsInline = true;
      video.muted = true;
      const old = tile.querySelector("video");
      if (old) old.replaceWith(video); else tile.prepend(video);
      setThumbVideo("local", "You", pub.track.attach());
    }
    updateShareButton();
    renderPeople();
  }

  function onLocalUnpublished(pub) {
    if (pub.source === Track.Source.ScreenShare) {
      if (pub.track) pub.track.detach().forEach((el) => el.remove());
      removeTile("local");
    }
    updateShareButton();
    renderPeople();
  }

  function onDisconnected(reason) {
    clearInterval(endsTimer);
    for (const tile of document.querySelectorAll("#stage .tile")) tile.remove();
    $("shares").replaceChildren();
    focusedKey = null;
    $("stage").classList.remove("focus");
    $("people-box").open = false;
    $("empty").hidden = false;
    room = null;
    document.title = "ScreenShare";
    if (leaving) {
      showLobby("name", "You left the session. Join again with the button above.");
      return;
    }
    switch (reason) {
      case DisconnectReason.ROOM_DELETED:
      case DisconnectReason.ROOM_CLOSED:
        storeCode("");
        showLobby("code", "The session has ended.");
        break;
      case DisconnectReason.PARTICIPANT_REMOVED:
        showLobby("name", "You were removed from the session.");
        break;
      case DisconnectReason.DUPLICATE_IDENTITY:
        showLobby("name", "You joined from somewhere else.");
        break;
      default:
        showLobby("name", "You were disconnected. Press Join to go back in.");
    }
  }

  // ---- Tiles ----------------------------------------------------------

  function findTile(key) {
    for (const t of document.querySelectorAll("#stage .tile")) {
      if (t.dataset.key === key) return t;
    }
    return null;
  }

  function ensureTile(key, label, local) {
    let tile = findTile(key);
    if (tile) return tile;
    tile = document.createElement("div");
    tile.className = "tile" + (local ? " local" : "");
    tile.dataset.key = key;

    const caption = document.createElement("div");
    caption.className = "caption";
    const name = document.createElement("span");
    name.className = "name";
    name.textContent = local ? "Your screen" : label;
    caption.append(name);

    const mute = document.createElement("button");
    mute.type = "button";
    mute.className = "mute";
    mute.hidden = true;
    mute.addEventListener("click", (e) => {
      e.stopPropagation();
      tile.dataset.muted = tile.dataset.muted === "1" ? "" : "1";
      applyMute(tile);
    });
    caption.append(mute);

    const full = document.createElement("button");
    full.type = "button";
    full.textContent = "Full screen";
    full.addEventListener("click", (e) => {
      e.stopPropagation();
      if (document.fullscreenElement) document.exitFullscreen();
      else if (tile.requestFullscreen) tile.requestFullscreen().catch(() => {});
    });
    if (document.fullscreenEnabled) caption.append(full);

    tile.append(caption);
    tile.addEventListener("click", () => toggleFocus(key));
    $("stage").append(tile);
    $("empty").hidden = true;
    return tile;
  }

  function applyMute(tile) {
    const muted = tile.dataset.muted === "1";
    for (const a of tile.querySelectorAll("audio")) a.muted = muted;
    const btn = tile.querySelector(".mute");
    if (btn) btn.textContent = muted ? "Unmute" : "Mute";
  }

  function removeTile(key) {
    const thumb = findThumb(key);
    if (thumb) thumb.remove();
    const tile = findTile(key);
    if (tile) tile.remove();
    if (focusedKey === key) setFocus(null);
    $("empty").hidden = !!document.querySelector("#stage .tile");
  }

  // Clicking a screen or its thumbnail shows it big, with the others only
  // in the bar; clicking it again shows all of them.
  function toggleFocus(key) {
    setFocus(focusedKey === key ? null : key);
  }

  function setFocus(key) {
    focusedKey = key && findTile(key) ? key : null;
    for (const t of document.querySelectorAll("#stage .tile")) {
      t.classList.toggle("focused", t.dataset.key === focusedKey);
    }
    $("stage").classList.toggle("focus", !!focusedKey);
    for (const li of $("shares").children) {
      li.firstChild.setAttribute("aria-pressed", String(li.dataset.key === focusedKey));
    }
  }

  // ---- Thumbnails in the bar --------------------------------------------

  function findThumb(key) {
    for (const li of $("shares").children) {
      if (li.dataset.key === key) return li;
    }
    return null;
  }

  // Each thumbnail plays its own small copy of the screen. LiveKit sends
  // the layer the largest visible copy needs, so a screen shown only here
  // costs a low-resolution stream.
  function setThumbVideo(key, label, video) {
    let li = findThumb(key);
    if (!li) {
      li = document.createElement("li");
      li.dataset.key = key;
      const btn = document.createElement("button");
      btn.type = "button";
      btn.title = key === "local" ? "Your screen" : label + "'s screen";
      btn.setAttribute("aria-pressed", "false");
      const name = document.createElement("span");
      name.className = "name";
      name.textContent = label;
      btn.append(name);
      btn.addEventListener("click", () => toggleFocus(key));
      li.append(btn);
      if (key === "local") $("shares").prepend(li); else $("shares").append(li);
    }
    const btn = li.firstChild;
    video.playsInline = true;
    video.muted = true;
    video.tabIndex = -1;
    const old = btn.querySelector("video");
    if (old) old.replaceWith(video); else btn.prepend(video);
    setFocus(focusedKey);
  }

  // ---- Bar --------------------------------------------------------------

  function renderPeople() {
    if (!room) return;
    const list = $("people");
    list.replaceChildren();
    const add = (p, me) => {
      const li = document.createElement("li");
      li.textContent = me ? (p.name || "You") + " (you)" : (p.name || p.identity);
      if (me) li.classList.add("me");
      if (p.isScreenShareEnabled) {
        li.classList.add("sharing");
        li.title = "Sharing their screen";
      }
      list.append(li);
    };
    add(room.localParticipant, true);
    $("people-count").textContent = String(room.remoteParticipants.size + 1);
    const others = [...room.remoteParticipants.values()]
      .sort((a, b) => (a.name || "").localeCompare(b.name || ""));
    for (const p of others) add(p, false);
  }

  function updateShareButton() {
    const on = !!(room && room.localParticipant.isScreenShareEnabled);
    $("share").textContent = on ? "Stop sharing" : "Share screen";
    $("share").classList.toggle("danger", on);
  }

  function updateAudioButton() {
    $("audio-start").hidden = !room || room.canPlaybackAudio;
  }

  function updateEnds() {
    if (!expiresAt) return;
    const t = expiresAt.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    const sameDay = expiresAt.toDateString() === new Date().toDateString();
    $("room-ends").textContent = "Ends " + (sameDay ? "at " + t : expiresAt.toLocaleDateString() + " " + t);
  }

  function notice(text) {
    $("room-notice").textContent = text;
    $("room-notice").hidden = !text;
  }

  $("share").addEventListener("click", async () => {
    if (!room) return;
    const on = room.localParticipant.isScreenShareEnabled;
    $("share").disabled = true;
    try {
      await room.localParticipant.setScreenShareEnabled(!on, {
        audio: true, // tab or system audio, where the browser offers it
        contentHint: "detail",
        // The screen's own resolution, up to 4K. LiveKit's `resolution`
        // option would ask for an exact ("ideal") size, which scales every
        // screen to it; a zero size turns that off, so these limits apply.
        resolution: { width: 0, height: 0 },
        video: {
          width: { max: SCREEN_MAX.width },
          height: { max: SCREEN_MAX.height },
          frameRate: { max: SCREEN_MAX.fps },
        },
        selfBrowserSurface: "exclude",
        surfaceSwitching: "include",
        systemAudio: "include",
      }, {
        // The top layer; LiveKit adds lower simulcast layers below it, which
        // small tiles and slow connections get instead. Under load the
        // encoder keeps the resolution and drops frames, so text stays sharp.
        screenShareEncoding: { maxBitrate: SCREEN_MAX.bitrate, maxFramerate: SCREEN_MAX.fps },
      });
      notice("");
    } catch (e) {
      // Cancelling the browser's picker lands here too; that's not an error.
      if (!(e && e.name === "NotAllowedError")) {
        notice("Couldn't share your screen: " + ((e && e.message) || e));
      }
    } finally {
      $("share").disabled = false;
      updateShareButton();
    }
  });

  $("audio-start").addEventListener("click", async () => {
    if (room) await room.startAudio();
    updateAudioButton();
  });

  $("leave").addEventListener("click", async () => {
    if (!room) return;
    leaving = true;
    await room.disconnect();
  });

  document.addEventListener("DOMContentLoaded", init);
})();
