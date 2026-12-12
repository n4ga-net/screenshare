"use strict";

// Copy buttons on the "session created" page. The clipboard API needs HTTPS,
// which the admin route has; if it fails, the text can still be selected.
document.addEventListener("DOMContentLoaded", () => {
  for (const btn of document.querySelectorAll("button[data-copy]")) {
    const label = btn.textContent;
    btn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(btn.dataset.copy);
        btn.textContent = "Copied";
      } catch (e) {
        btn.textContent = "Couldn't copy: select it instead";
      }
      setTimeout(() => { btn.textContent = label; }, 2000);
    });
  }
});

// Forms marked data-confirm (ending a session) ask first.
document.addEventListener("submit", (e) => {
  const msg = e.target.dataset && e.target.dataset.confirm;
  if (msg && !confirm(msg)) e.preventDefault();
});
