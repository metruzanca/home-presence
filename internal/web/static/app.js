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
      const res = await fetch("/api/state", { headers: { Accept: "application/json" } });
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
    const unread = document.querySelector("[data-unread]");
    if (unread && typeof state.notifications_unread === "number") {
      unread.textContent = state.notifications_unread;
      unread.hidden = state.notifications_unread === 0;
    }
  }

  // Refresh relative times in the footer and router pill every 30s.
  setInterval(refresh, 20000);
  document.addEventListener("visibilitychange", function () {
    if (!document.hidden) refresh();
  });
})();
