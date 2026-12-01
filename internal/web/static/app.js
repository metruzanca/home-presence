// Small live updates: patch person state and predicted return without a reload.
(function () {
  const labels = { home: "Home", away: "Away", unknown: "Unknown" };

  function fmtTime(iso) {
    if (!iso) return null;
    const d = new Date(iso);
    if (isNaN(d)) return null;
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
  }

  async function refresh() {
    if (document.hidden) return;
    let state;
    try {
      const res = await fetch("/api/state", { headers: { Accept: "application/json" }, cache: "no-store" });
      if (!res.ok) return;
      state = await res.json();
    } catch (e) {
      return;
    }
    for (const p of state.people || []) {
      const badge = document.querySelector('[data-person-state="' + p.id + '"]');
      if (badge) {
        badge.textContent = labels[p.state] || p.state;
        badge.className = "badge state-" + p.state;
      }
      const ret = document.querySelector('[data-person-return="' + p.id + '"]');
      if (ret && p.return) {
        const t = fmtTime(p.return.at);
        if (t) ret.textContent = t;
      }
    }
    const dot = document.querySelector(".router");
    if (dot && state.router) {
      dot.classList.toggle("ok", !!state.router.ok);
      dot.classList.toggle("bad", !state.router.ok);
    }
    const link = document.querySelector("[data-notifications-link]");
    if (link && typeof state.notifications_unread === "number") {
      let badge = link.querySelector(".nav-count");
      if (state.notifications_unread > 0) {
        if (!badge) {
          badge = document.createElement("span");
          badge.className = "nav-count";
          link.appendChild(badge);
        }
        badge.textContent = state.notifications_unread;
      } else if (badge) {
        badge.remove();
      }
    }
  }

  // Refresh relative times in the footer and router pill every 30s.
  setInterval(refresh, 20000);
  document.addEventListener("visibilitychange", function () {
    if (!document.hidden) refresh();
  });
})();

// Collapse the navigation into a menu button on narrow screens.
(function () {
  const topbar = document.querySelector("[data-topbar]");
  const toggle = document.querySelector("[data-nav-toggle]");
  if (!topbar || !toggle) return;

  function setOpen(open) {
    topbar.classList.toggle("nav-open", open);
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
    toggle.setAttribute("aria-label", open ? "Close menu" : "Open menu");
  }

  toggle.addEventListener("click", function () {
    setOpen(!topbar.classList.contains("nav-open"));
  });
  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape") setOpen(false);
  });
  document.addEventListener("click", function (event) {
    if (!topbar.contains(event.target)) setOpen(false);
  });
  document.querySelectorAll(".nav a").forEach(function (link) {
    link.addEventListener("click", function () { setOpen(false); });
  });
  window.addEventListener("resize", function () {
    if (window.innerWidth > 720) setOpen(false);
  });
})();
