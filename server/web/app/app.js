/* CVMS server web app. */
(function () {
  "use strict";
  const { el, t, api, btn, icon, fmt } = CVMS;
  const S = { me: null, clients: [], cams: [], camByID: new Map(), layouts: [], favs: new Set(), cleanup: null, refresh: null, ws: null };

  /* ================================================================ boot */
  async function main() {
    await CVMS.i18n.load(CVMS.i18n.initial());
    CVMS.onUnauthorized = () => { if (S.me) { S.me = null; teardownLive(); showLogin(); } };
    try {
      S.me = await api("/api/me", { noAuthRedirect: true });
    } catch (e) {
      return showLogin();
    }
    afterLogin();
  }

  function showLogin() {
    CVMS.loginScreen({
      brandSub: "Server",
      title: t("auth.lead_server"),
      version: S.version || "",
      onSubmit: async (u, p) => {
        S.me = await api("/api/login", { method: "POST", body: { username: u, password: p }, noAuthRedirect: true });
        afterLogin();
      },
    });
    api("/api/ping", { noAuthRedirect: true }).then((r) => { S.version = r.version; const v = document.querySelector(".auth-foot .mono"); if (v) v.textContent = "v" + r.version; }).catch(() => {});
  }

  async function afterLogin() {
    if (S.me.lang && S.me.lang !== CVMS.i18n.lang) await CVMS.i18n.load(S.me.lang);
    CVMS.i18n.listeners.length = 0;
    CVMS.shell.mount({
      brandSub: "Server",
      version: S.me.version,
      user: S.me,
      nav: buildNav,
      onLogout: logout,
      onLang: (lang) => { api("/api/me/lang", { method: "PUT", body: { lang } }).catch(() => {}); CVMS.router.resolve(); },
    });
    CVMS.shell.setConn("warn", t("conn.connecting"));
    Activity.init(S.me.viewer_idle_minutes || 0);
    await refreshData();
    connectEvents();
    registerRoutes();
    CVMS.router.start();
  }

  async function logout() {
    try { await api("/api/logout", { method: "POST" }); } catch (e) { /* ignore */ }
    S.me = null;
    teardownLive();
    showLogin();
  }

  function teardownLive() {
    if (S.cleanup) { S.cleanup(); S.cleanup = null; }
    if (S.ws) { S.ws.onclose = null; S.ws.close(); S.ws = null; }
    clearTimeout(S.wsTimer);
  }

  /* ================================================================ data */
  async function refreshData() {
    try {
      const [clients, layouts, favs] = await Promise.all([api("/api/clients"), api("/api/layouts"), api("/api/favorites")]);
      S.clients = clients || [];
      S.layouts = layouts || [];
      S.favs = new Set(favs || []);
      S.cams = [];
      S.camByID = new Map();
      for (const c of S.clients) {
        if (c.status !== "approved") continue;
        for (const cam of c.cameras) {
          cam.client = c;
          S.cams.push(cam);
          S.camByID.set(cam.id, cam);
        }
      }
      CVMS.shell.renderNav();
      if (S.refresh) S.refresh();
    } catch (e) {
      if (e.status !== 401) CVMS.err(e);
    }
  }

  /* Live status patches: update in place instead of reloading everything. */
  let navTimer = null;
  function scheduleNav() {
    if (navTimer) return;
    navTimer = setTimeout(() => { navTimer = null; CVMS.shell.renderNav(); }, 1000);
  }
  function notifyStatus() { if (S.onStatus) S.onStatus(); }
  function patchCamera(d) {
    const cam = S.camByID.get(d.camera_id);
    if (!cam) return;
    if (cam.online === d.online) return;
    cam.online = d.online && cam.client.online;
    scheduleNav();
    notifyStatus();
  }
  function patchClient(d) {
    const c = S.clients.find((x) => x.id === d.client_id);
    if (!c) { refreshData(); return; }
    c.online = d.online;
    c.last_seen = d.last_seen;
    if (!d.online) c.cameras.forEach((k) => { k.online = false; });
    scheduleNav();
    notifyStatus();
  }

  function connectEvents() {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(proto + "//" + location.host + "/api/events");
    S.ws = ws;
    ws.onopen = () => CVMS.shell.setConn("ok", t("conn.live"));
    ws.onmessage = (ev) => {
      let m;
      try { m = JSON.parse(ev.data); } catch (e) { return; }
      if (m.type === "clients") refreshData();
      else if (m.type === "camera_status") patchCamera(m.data);
      else if (m.type === "client_status") patchClient(m.data);
    };
    ws.onclose = () => {
      if (!S.me) return;
      CVMS.shell.setConn("off", t("conn.offline"));
      S.wsTimer = setTimeout(() => { if (S.me) { connectEvents(); refreshData(); } }, 3000);
    };
  }

  /* ================================================================ nav */
  function buildNav() {
    const sections = [{
      items: [{ href: "#/favorites", icon: "star", label: t("nav.favorites"), count: S.favs.size || null }],
    }];
    const approved = S.clients.filter((c) => c.status === "approved");
    const offlineOnly = CVMS.store.get("cvms.nav.offline") === "1";
    const offline = approved.filter((c) => !c.online).length;
    sections.push({
      title: t("nav.clients"),
      key: "clients",
      searchable: true,
      badge: approved.length > 8 ? (offline ? offline + "/" : "") + approved.length : null,
      empty: offlineOnly ? t("nav.no_offline") : t("nav.no_clients"),
      actions: approved.length ? [{ icon: "wifioff", title: t("nav.offline_only"), active: offlineOnly, onClick: () => { CVMS.store.set("cvms.nav.offline", offlineOnly ? "0" : "1"); CVMS.shell.renderNav(); } }] : [],
      items: approved
        .filter((c) => !offlineOnly || !c.online)
        .map((c) => ({ href: "#/client/" + c.id, dot: c.online ? "ok" : "off", label: c.name, count: c.cameras.length })),
    });
    if (S.me && S.me.role === "admin") {
      const pending = S.clients.filter((c) => c.status === "pending").length;
      sections.push({
        title: t("nav.admin"),
        items: [
          { href: "#/admin/clients", icon: "server", label: t("nav.manage_clients"), count: pending || null, countClass: "warn" },
          { href: "#/admin/users", icon: "users", label: t("nav.users") },
          { href: "#/admin/audit", icon: "list", label: t("nav.audit") },
          { href: "#/settings", icon: "settings", label: t("nav.settings") },
        ],
      });
    }
    return sections;
  }

  function page(title, sub, flush) {
    if (S.cleanup) { S.cleanup(); S.cleanup = null; }
    S.refresh = null;
    S.onStatus = null;
    CVMS.shell.setTitle(title, sub);
    CVMS.shell.setActions();
    return CVMS.shell.content(flush);
  }

  function registerRoutes() {
    const R = CVMS.router;
    R.add("/", () => R.go(S.favs.size ? "/favorites" : "/grid"));
    R.add("/dashboard", dashboardPage);
    R.add("/grid", () => gridPage({ mode: "all" }));
    R.add("/favorites", () => gridPage({ mode: "favorites" }));
    R.add("/client/:id", (p) => gridPage({ mode: "client", clientId: +p.id }));
    R.add("/layout/:id", (p) => gridPage({ mode: "layout", layoutId: +p.id }));
    R.add("/layouts", layoutsPage);
    R.add("/admin/clients", () => adminGuard(clientsPage));
    R.add("/admin/users", () => adminGuard(usersPage));
    R.add("/admin/users/:id", (p) => adminGuard(() => userPage(+p.id)));
    R.add("/admin/audit", () => adminGuard(auditPage));
    R.add("/settings", () => adminGuard(settingsPage));
    R.fallback = () => R.go("/");
  }

  function adminGuard(fn) {
    if (!S.me || S.me.role !== "admin") return CVMS.router.go("/");
    fn();
  }

  /* ================================================================ activity (traffic saving) */
  const Activity = {
    listeners: new Set(),
    paused: false,
    idle: false,
    timer: null,
    minutes: 0,
    overlay: null,
    init(minutes) {
      this.minutes = minutes;
      if (this.inited) return;
      this.inited = true;
      const reset = () => this.touch();
      ["mousemove", "mousedown", "keydown", "touchstart", "wheel"].forEach((e) => document.addEventListener(e, reset, { passive: true }));
      document.addEventListener("visibilitychange", () => this.update());
      this.touch();
    },
    touch() {
      if (this.idle) return; // must click the overlay to resume
      clearTimeout(this.timer);
      if (this.minutes > 0) this.timer = setTimeout(() => { this.idle = true; this.showOverlay(); this.update(); }, this.minutes * 60000);
    },
    showOverlay() {
      if (this.overlay) return;
      const resume = () => { this.overlay.remove(); this.overlay = null; this.idle = false; this.touch(); this.update(); };
      this.overlay = el("div", { class: "idle-overlay" },
        el("div", { class: "idle-card" }, icon("pause"), el("h3", null, t("idle.title")), el("p", null, t("idle.text")),
          btn({ label: t("idle.resume"), icon: "play", kind: "primary", onClick: resume })));
      document.body.appendChild(this.overlay);
    },
    update() {
      const paused = document.hidden || this.idle;
      if (paused === this.paused) return;
      this.paused = paused;
      this.listeners.forEach((f) => f(paused));
    },
    on(f) { this.listeners.add(f); return () => this.listeners.delete(f); },
  };

  /* ================================================================ dashboard */
  async function dashboardPage() {
    const c = page(t("nav.dashboard"));
    const statsBox = el("div", { class: "stats" });
    const listBox = el("div", { class: "card" });
    c.append(statsBox, listBox);
    const stat = (ic, cls, value, label) => el("div", { class: "stat" }, el("div", { class: "stat-icon " + cls }, icon(ic)), el("div", null, el("div", { class: "stat-value" }, value), el("div", { class: "stat-label" }, label)));
    async function render() {
      let info;
      try { info = await api("/api/info"); } catch (e) { return CVMS.err(e); }
      CVMS.clear(statsBox).append(
        stat("server", "", info.clients_online + " / " + info.clients, t("dash.clients_online")),
        stat("camera", "ok", info.cameras_online + " / " + info.cameras, t("dash.cameras_online")),
        S.me.role === "admin" ? stat("clock", info.pending ? "warn" : "", String(info.pending || 0), t("dash.pending")) : null,
        S.me.role === "admin" ? stat("users", "", String(info.users || 0), t("dash.users")) : null);
      renderList();
    }
    const dl = { q: "", page: 1 };
    function renderList() {
      const all = S.clients.filter((x) => x.status === "approved");
      const q = dl.q.toLowerCase();
      const filtered = all.filter((x) => !q || x.name.toLowerCase().includes(q) || (x.hostname || "").toLowerCase().includes(q))
        .sort((a, b) => (a.online === b.online ? a.name.localeCompare(b.name) : a.online ? 1 : -1)); // offline first
      const pg = CVMS.paginate(filtered, dl.page, 25);
      dl.page = pg.page;
      const approved = pg.items;
      search.style.display = all.length > 10 ? "" : "none";
      CVMS.clear(listBody).append(
        approved.length ? el("div", { class: "table-wrap", style: { marginTop: "8px" } }, el("table", { class: "table" },
          el("thead", null, el("tr", null, el("th", null, t("col.name")), el("th", null, t("col.status")), el("th", null, t("col.cameras")), el("th", null, t("col.last_seen")), el("th"))),
          el("tbody", null, approved.map((x) => {
            const online = x.cameras.filter((k) => k.online).length;
            return el("tr", null,
              el("td", null, el("div", { class: "row" }, el("span", { class: "dot " + (x.online ? "ok" : "off") }), el("b", null, x.name))),
              el("td", null, CVMS.statusBadge(x.online)),
              el("td", null, online + " / " + x.cameras.length),
              el("td", { class: "muted" }, x.online ? t("status.now") : fmt.ago(x.last_seen)),
              el("td", { class: "actions" }, btn({ label: t("common.open"), icon: "eye", size: "sm", onClick: () => CVMS.router.go("/client/" + x.id) })));
          })))) : CVMS.emptyState("server", all.length ? t("common.no_match") : t("dash.no_clients"), all.length ? "" : S.me.role === "admin" ? t("dash.no_clients_admin") : t("dash.no_clients_user")),
        pg.pages > 1 ? el("div", { class: "card-body row", style: { justifyContent: "flex-end" } }, CVMS.pager(pg.page, pg.pages, (p) => { dl.page = p; renderList(); })) : null);
    }
    const search = CVMS.searchBox("", (v) => { dl.q = v; dl.page = 1; renderList(); });
    const listBody = el("div");
    listBox.append(el("div", { class: "card-head" }, el("div", null, el("h3", { class: "card-title" }, t("nav.clients")), el("p", { class: "card-sub" }, t("dash.clients_sub"))), search), listBody);
    S.refresh = render;
    S.onStatus = renderList;
    render();
  }

  /* ================================================================ live grid */
  function camLabel(cam) { return cam.name; }

  function gridPage(opts) {
    let layout = null;
    if (opts.mode === "layout") {
      layout = S.layouts.find((l) => l.id === opts.layoutId);
      if (!layout) return CVMS.router.go("/layouts");
    }
    const client = opts.mode === "client" ? S.clients.find((c) => c.id === opts.clientId) : null;
    if (opts.mode === "client" && !client) return CVMS.router.go("/grid");
    const fav = opts.mode === "favorites";
    const title = layout ? layout.name : client ? client.name : fav ? t("nav.favorites") : t("nav.live");
    const c = page(title, null, true);
    const orderKey = "cvms.order." + (client ? "c" + client.id : fav ? "fav" : "all");
    const st = {
      size: layout ? layout.grid : +(CVMS.store.get("cvms.grid") || 2),
      page: 1,
      loc: "",
      client: 0,
      q: "",
      order: layout ? layout.cameras.slice() : JSON.parse(CVMS.store.get(orderKey) || "[]"),
    };
    const players = new Map();
    let viewer = null;
    let sig = "";

    function allCams() {
      if (layout) return st.order.map((id) => S.camByID.get(id)).filter(Boolean);
      let list = client ? S.cams.filter((k) => k.client.id === client.id) : S.cams.slice();
      if (fav) list = list.filter((k) => S.favs.has(k.id));
      if (st.client) list = list.filter((k) => k.client.id === st.client);
      if (st.loc) list = list.filter((k) => (k.location || "") === st.loc);
      if (st.q) { const q = st.q.toLowerCase(); list = list.filter((k) => k.name.toLowerCase().includes(q) || (k.location || "").toLowerCase().includes(q) || k.client.name.toLowerCase().includes(q)); }
      const pos = new Map(st.order.map((id, i) => [id, i]));
      return list.sort((a, b) => (pos.has(a.id) ? pos.get(a.id) : 1e9 + a.id) - (pos.has(b.id) ? pos.get(b.id) : 1e9 + b.id));
    }

    const wrap = el("div", { class: "grid-wrap" });
    const toolbar = el("div", { class: "toolbar" });
    const area = el("div", { class: "grid-area" });
    wrap.append(toolbar, area);
    c.appendChild(wrap);

    function sizeGroup() {
      return el("div", { class: "btn-group" }, [1, 2, 3, 4].map((n) => {
        const b = btn({ label: n + "×" + n, size: "sm", onClick: () => setSize(n) });
        if (n === st.size) b.classList.add("active");
        return b;
      }));
    }
    function setSize(n) {
      st.size = n; st.page = 1;
      if (layout) { layout.grid = n; saveLayout(); } else CVMS.store.set("cvms.grid", String(n));
      render(true);
    }

    function renderToolbar(list, pages) {
      CVMS.clear(toolbar);
      toolbar.append(sizeGroup());
      if (!layout && !client) {
        const withCams = S.clients.filter((x) => x.status === "approved" && x.cameras.length).sort((a, b) => a.name.localeCompare(b.name));
        if (withCams.length > 1) {
          const cs = el("select", { class: "select", style: { width: "auto", maxWidth: "200px", height: "26px", fontSize: "12px" } },
            el("option", { value: "0" }, t("grid.all_clients")), withCams.map((x) => el("option", { value: x.id, selected: x.id === st.client }, x.name + " (" + x.cameras.length + ")")));
          cs.onchange = () => { st.client = +cs.value; st.page = 1; render(true); };
          toolbar.append(cs);
        }
      }
      if (!layout) {
        const locs = [...new Set((client ? S.cams.filter((k) => k.client.id === client.id) : S.cams).map((k) => k.location).filter(Boolean))].sort();
        if (locs.length) {
          const sel = el("select", { class: "select", style: { width: "auto", height: "26px", fontSize: "12px" } },
            el("option", { value: "" }, t("grid.all_locations")), locs.map((l) => el("option", { value: l, selected: l === st.loc }, l)));
          sel.onchange = () => { st.loc = sel.value; st.page = 1; render(true); };
          toolbar.append(sel);
        }
        const q = el("input", { class: "input", placeholder: t("common.search"), value: st.q, style: { width: "180px", height: "26px", fontSize: "12px" } });
        q.oninput = () => { st.q = q.value; st.page = 1; render(true); setTimeout(() => { const n = toolbar.querySelector("input"); if (n) { n.focus(); n.setSelectionRange(n.value.length, n.value.length); } }, 0); };
        toolbar.append(q);
      }
      toolbar.append(el("span", { class: "muted", style: { fontSize: "12px" } }, t("grid.count", { n: list.length })));
      toolbar.append(el("div", { class: "spacer" }));
      toolbar.append(CVMS.pager(st.page, pages, (p) => { st.page = p; render(true); }));
      if (layout) {
        toolbar.append(btn({ label: t("layout.edit_cameras"), icon: "edit", size: "sm", onClick: editLayoutCameras }));
      }
      toolbar.append(btn({ icon: "maximize", size: "sm", title: t("grid.fullscreen"), onClick: () => { const n = document.getElementById("view"); if (document.fullscreenElement) document.exitFullscreen(); else if (n.requestFullscreen) n.requestFullscreen(); } }));
    }

    function stopPlayers() { players.forEach((p) => p.destroy()); players.clear(); }

    function render(force) {
      const list = allCams();
      const per = st.size * st.size;
      const pages = Math.max(1, Math.ceil(list.length / per));
      if (st.page > pages) st.page = pages;
      const slice = list.slice((st.page - 1) * per, st.page * per);
      const newSig = st.size + "|" + slice.map((k) => k.id).join(",");
      if (force || newSig !== sig || !toolbar.firstChild) renderToolbar(list, pages);
      if (!force && newSig === sig) {
        // same cameras on the page: update names and rebuild only the tiles
        // whose online state changed (other players keep running)
        slice.forEach((k) => {
          const old = area.querySelector('.tile[data-id="' + k.id + '"]');
          if (!old) return;
          if (old.dataset.online !== String(!!k.online)) {
            const p = players.get(k.id);
            // video still arrives: an offline status report is stale, keep
            // the running player (it shows its own error if frames stop)
            if (!k.online && p && p.kind === "playing") return;
            if (p) { p.destroy(); players.delete(k.id); }
            const nt = tile(k);
            old.replaceWith(nt);
            const np = players.get(k.id);
            if (np && !Activity.paused && !viewer) np.start();
          } else {
            const n = old.querySelector(".tile-name");
            if (n) n.textContent = camLabel(k);
          }
        });
        return;
      }
      sig = newSig;
      stopPlayers();
      CVMS.clear(area);
      if (!list.length) {
        area.appendChild(CVMS.emptyState(fav ? "star" : "camera", fav ? t("fav.empty") : t("grid.empty"), layout ? t("grid.empty_layout") : fav ? t("fav.empty_text") : t("grid.empty_text"),
          layout ? btn({ label: t("layout.edit_cameras"), icon: "edit", kind: "primary", onClick: editLayoutCameras }) : null));
        return;
      }
      const grid = el("div", { class: "cam-grid fit g" + st.size, style: { width: "100%" } });
      slice.forEach((cam) => grid.appendChild(tile(cam)));
      for (let i = slice.length; i < per; i++) grid.appendChild(el("div", { class: "tile empty" }, icon("camera")));
      grid.querySelectorAll(".tile.empty svg").forEach((s) => { s.style.width = "28px"; s.style.height = "28px"; s.style.opacity = ".3"; });
      area.appendChild(grid);
      if (!Activity.paused && !viewer) players.forEach((p) => p.start());
    }

    let dragID = null;
    function tile(cam) {
      const badges = el("div", { class: "tile-badges" });
      const name = el("span", { class: "tile-name" }, camLabel(cam));
      const n = el("div", { class: "tile" + (cam.online ? "" : " offline"), "data-id": cam.id, "data-online": String(!!cam.online), draggable: "true", title: cam.client.name + " · " + cam.name + "\n" + t("grid.dblclick") },
        el("div", { class: "tile-bar" }, el("span", { class: "dot " + (cam.online ? "ok" : "off") }), name, badges));
      if (cam.location) badges.append(el("span", { class: "badge loc" }, cam.location));
      const hasSub = !!(cam.sub && cam.sub.available);
      const codec = hasSub ? cam.sub.codec : cam.main.codec;
      badges.append(hasSub
        ? (cam.sub.virtual
          ? el("span", { class: "badge badge-codec", title: t("grid.virtual_sub") }, "SUB*")
          : el("span", { class: "badge badge-codec", title: t("grid.stream_sub") }, "SUB"))
        : el("span", { class: "badge badge-codec stream-main", title: t("grid.no_sub") }, "MAIN"));
      if (codec) badges.append(el("span", { class: "badge badge-codec" }, codec.toUpperCase()));
      const star = el("button", { class: "tile-star" + (S.favs.has(cam.id) ? " on" : ""), type: "button", title: t("fav.toggle"), draggable: "false" }, icon("star"));
      star.addEventListener("click", (e) => { e.stopPropagation(); toggleFav(cam, star); });
      star.addEventListener("dblclick", (e) => e.stopPropagation());
      n.appendChild(star);
      n.addEventListener("dblclick", () => openViewer(cam));
      n.addEventListener("dragstart", (e) => { dragID = cam.id; n.classList.add("dragging"); e.dataTransfer.effectAllowed = "move"; e.dataTransfer.setData("text/plain", String(cam.id)); });
      n.addEventListener("dragend", () => { n.classList.remove("dragging"); area.querySelectorAll(".drag-over").forEach((x) => x.classList.remove("drag-over")); });
      n.addEventListener("dragover", (e) => { if (dragID && dragID !== cam.id) { e.preventDefault(); n.classList.add("drag-over"); } });
      n.addEventListener("dragleave", () => n.classList.remove("drag-over"));
      n.addEventListener("drop", (e) => { e.preventDefault(); n.classList.remove("drag-over"); if (dragID && dragID !== cam.id) swap(dragID, cam.id); dragID = null; });
      if (cam.online) {
        players.set(cam.id, new CVMS.Player(n, { cameraId: cam.id, profile: "sub", codec: codec }));
      } else {
        const img = el("img", { alt: "", src: "/api/cameras/" + cam.id + "/snapshot?profile=sub&preview=1" });
        img.onerror = () => img.remove();
        img.style.opacity = ".35";
        n.prepend(img);
        n.appendChild(el("div", { class: "tile-state" }, el("div", null, icon("wifioff"), el("div", null, t("status.offline")))));
        n.querySelector(".tile-state svg").style.cssText = "width:22px;height:22px;margin-bottom:4px";
      }
      return n;
    }

    async function toggleFav(cam, star) {
      const on = !S.favs.has(cam.id);
      if (on) S.favs.add(cam.id); else S.favs.delete(cam.id);
      star.classList.toggle("on", on);
      CVMS.shell.renderNav();
      try {
        await api("/api/favorites/" + cam.id, { method: on ? "PUT" : "DELETE" });
        if (fav && !on) render(true);
      } catch (e) {
        if (on) S.favs.delete(cam.id); else S.favs.add(cam.id);
        star.classList.toggle("on", !on);
        CVMS.shell.renderNav();
        CVMS.err(e);
      }
    }

    function swap(a, b) {
      const ids = allCams().map((k) => k.id);
      const ia = ids.indexOf(a), ib = ids.indexOf(b);
      if (ia < 0 || ib < 0) return;
      [ids[ia], ids[ib]] = [ids[ib], ids[ia]];
      if (layout) {
        st.order = ids;
        layout.cameras = ids;
        saveLayout();
      } else {
        const rest = st.order.filter((id) => !ids.includes(id));
        st.order = ids.concat(rest);
        CVMS.store.set(orderKey, JSON.stringify(st.order));
      }
      render(true);
    }

    function openViewer(cam) {
      players.forEach((p) => p.stop());
      const body = el("div", { class: "viewer-body live" });
      const badges = el("div", { class: "row" });
      const close = () => {
        p.destroy(); v.remove(); document.removeEventListener("keydown", onKey); viewer = null;
        if (!Activity.paused) players.forEach((x) => x.start());
      };
      const onKey = (e) => { if (e.key === "Escape") close(); };
      const v = el("div", { class: "viewer" },
        el("div", { class: "viewer-head" },
          el("span", { class: "dot " + (cam.online ? "ok" : "off") }),
          el("div", { class: "viewer-title" }, cam.client.name + " · " + cam.name),
          badges,
          btn({ icon: "maximize", kind: "ghost", title: t("grid.fullscreen"), onClick: () => { if (document.fullscreenElement) document.exitFullscreen(); else v.requestFullscreen && v.requestFullscreen(); } }),
          btn({ icon: "x", kind: "ghost", onClick: close })),
        body);
      v.addEventListener("dblclick", (e) => { if (e.target.closest(".viewer-body")) close(); });
      document.body.appendChild(v);
      document.addEventListener("keydown", onKey);
      const p = new CVMS.Player(body, {
        cameraId: cam.id, profile: "main", codec: cam.main.codec,
        onState: (s, info) => {
          CVMS.clear(badges);
          if (cam.main.width) badges.append(el("span", { class: "badge" }, fmt.res(cam.main.width, cam.main.height)));
          const cb = CVMS.codecBadge(info.codec || cam.main.codec, !!info.transcoded);
          if (cb) badges.append(cb);
          if (info.transport === "mse") badges.append(el("span", { class: "badge badge-warn" }, "WS"));
        },
      });
      viewer = { p, close };
      if (!Activity.paused) p.start();
    }

    async function saveLayout() {
      try {
        const saved = await api("/api/layouts/" + layout.id, { method: "PUT", body: { name: layout.name, grid: layout.grid, cameras: layout.cameras } });
        Object.assign(layout, saved);
      } catch (e) { CVMS.err(e); }
    }

    function saveAsLayout(list) {
      const name = el("input", { class: "input", required: true, maxlength: "80" });
      CVMS.modal({
        title: t("layout.save_as"),
        body: el("div", null, CVMS.field(t("col.name"), name), el("p", { class: "muted", style: { margin: 0, fontSize: "12px" } }, t("layout.save_hint", { n: list.length, g: st.size + "×" + st.size }))),
        actions: [{ label: t("common.cancel") }, {
          label: t("common.save"), kind: "primary", onClick: async () => {
            if (!name.value.trim()) throw new Error(t("err.name_required"));
            const l = await api("/api/layouts", { method: "POST", body: { name: name.value.trim(), grid: st.size, cameras: list.map((k) => k.id) } });
            S.layouts.push(l);
            CVMS.shell.renderNav();
            CVMS.toast(t("layout.saved"), "ok");
            CVMS.router.go("/layout/" + l.id);
          },
        }],
      });
    }

    function editLayoutCameras() {
      pickCameras(layout.cameras, async (ids) => {
        layout.cameras = ids;
        st.order = ids.slice();
        await saveLayout();
        render(true);
      });
    }

    if (layout) {
      CVMS.shell.setActions(
        btn({ icon: "edit", kind: "ghost", title: t("common.rename"), onClick: () => renameLayout(layout, () => CVMS.shell.setTitle(layout.name)) }),
        btn({ icon: "trash", kind: "ghost", title: t("common.delete"), onClick: () => deleteLayout(layout, () => CVMS.router.go("/layouts")) }));
    }

    const offAct = Activity.on((paused) => {
      if (paused) { players.forEach((p) => p.stop()); if (viewer) viewer.p.stop(); }
      else if (viewer) viewer.p.start();
      else players.forEach((p) => p.start());
    });
    S.cleanup = () => { offAct(); stopPlayers(); if (viewer) viewer.close(); };
    S.refresh = () => {
      if (layout && !S.layouts.includes(layout)) return;
      render(false);
    };
    S.onStatus = () => render(false);
    render(true);
  }

  /* ================================================================ layouts */
  function pickCameras(selected, onSave) {
    const chosen = new Set(selected);
    const groups = el("div");
    const counter = el("span", { class: "muted", style: { fontSize: "12px" } });
    const approved = S.clients.filter((c) => c.status === "approved" && c.cameras.length);
    let q = "";
    const collapsed = new Set(approved.length > 5 ? approved.map((c) => c.id) : []);
    const count = () => { counter.textContent = t("layout.selected", { n: chosen.size }); };
    function render() {
      CVMS.clear(groups);
      if (!approved.length) { groups.append(el("p", { class: "muted" }, t("grid.empty_text"))); return; }
      const needle = q.toLowerCase();
      let shown = 0;
      approved.forEach((c) => {
        const cams = c.cameras.filter((k) => !needle || k.name.toLowerCase().includes(needle) || (k.location || "").toLowerCase().includes(needle) || c.name.toLowerCase().includes(needle));
        if (!cams.length) return;
        shown++;
        const open = needle || !collapsed.has(c.id);
        const picked = cams.filter((k) => chosen.has(k.id)).length;
        const all = el("input", { type: "checkbox", checked: picked === cams.length, title: t("common.select_all") });
        all.indeterminate = picked > 0 && picked < cams.length;
        all.onchange = () => { cams.forEach((k) => (all.checked ? chosen.add(k.id) : chosen.delete(k.id))); render(); };
        const head = el("h4", { style: { cursor: "pointer" }, onclick: (e) => { if (e.target === all) return; if (collapsed.has(c.id)) collapsed.delete(c.id); else collapsed.add(c.id); render(); } },
          el("label", { class: "check", onclick: (e) => e.stopPropagation() }, all),
          el("span", { class: "dot " + (c.online ? "ok" : "off") }), c.name,
          el("span", { class: "dim", style: { fontWeight: 400 } }, picked + "/" + cams.length),
          icon(open ? "left" : "right", "nav-caret" + (open ? " open" : "")));
        groups.append(el("div", { class: "cam-pick-group" }, head,
          open ? el("div", { class: "list-check" }, cams.map((cam) => {
            const cb = el("input", { type: "checkbox", checked: chosen.has(cam.id) });
            cb.onchange = () => { if (cb.checked) chosen.add(cam.id); else chosen.delete(cam.id); all.checked = cams.every((k) => chosen.has(k.id)); all.indeterminate = !all.checked && cams.some((k) => chosen.has(k.id)); count(); };
            return el("label", { class: "check" }, cb, cam.name, cam.location ? el("span", { class: "dim" }, " · " + cam.location) : null);
          })) : null));
      });
      if (!shown) groups.append(el("p", { class: "muted" }, t("common.no_match")));
      count();
    }
    render();
    const body = el("div", null,
      el("div", { class: "list-tools" }, CVMS.searchBox("", (v) => { q = v; render(); }, { width: "260px" }), el("div", { class: "spacer", style: { flex: 1 } }), counter),
      groups);
    CVMS.modal({
      title: t("layout.edit_cameras"), wide: true, body,
      actions: [{ label: t("common.cancel") }, {
        label: t("common.save"), kind: "primary", onClick: async () => {
          // keep existing order, append new ones
          const ids = selected.filter((id) => chosen.has(id));
          chosen.forEach((id) => { if (!ids.includes(id)) ids.push(id); });
          await onSave(ids);
        },
      }],
    });
  }

  function renameLayout(l, done) {
    const name = el("input", { class: "input", value: l.name, maxlength: "80" });
    CVMS.modal({
      title: t("common.rename"), body: CVMS.field(t("col.name"), name),
      actions: [{ label: t("common.cancel") }, {
        label: t("common.save"), kind: "primary", onClick: async () => {
          if (!name.value.trim()) throw new Error(t("err.name_required"));
          const saved = await api("/api/layouts/" + l.id, { method: "PUT", body: { name: name.value.trim(), grid: l.grid, cameras: l.cameras } });
          Object.assign(l, saved);
          CVMS.shell.renderNav();
          if (done) done();
        },
      }],
    });
  }

  async function deleteLayout(l, done) {
    if (!(await CVMS.confirm(t("common.delete"), t("layout.delete_confirm", { name: l.name })))) return;
    try {
      await api("/api/layouts/" + l.id, { method: "DELETE" });
      S.layouts = S.layouts.filter((x) => x.id !== l.id);
      CVMS.shell.renderNav();
      if (done) done();
    } catch (e) { CVMS.err(e); }
  }

  function layoutsPage() {
    const c = page(t("nav.layouts"), t("layout.sub"));
    CVMS.shell.setActions(btn({ label: t("layout.new"), icon: "plus", kind: "primary", onClick: newLayout }));
    function render() {
      CVMS.clear(c);
      if (!S.layouts.length) {
        c.append(el("div", { class: "card" }, CVMS.emptyState("layout", t("layout.empty"), t("layout.empty_text"), btn({ label: t("layout.new"), icon: "plus", kind: "primary", onClick: newLayout }))));
        return;
      }
      c.append(el("div", { class: "layout-cards" }, S.layouts.map((l) => {
        const n = l.grid * l.grid;
        const mini = el("div", { class: "mini", style: { gridTemplateColumns: "repeat(" + l.grid + ",1fr)" } });
        for (let i = 0; i < n; i++) mini.append(el("span", { class: i < l.cameras.length ? "on" : "" }));
        const card = el("div", { class: "card layout-card", onclick: () => CVMS.router.go("/layout/" + l.id) },
          mini,
          el("div", { class: "lc-head" },
            el("span", { class: "lc-name" }, l.name),
            btn({ icon: "edit", kind: "ghost", size: "sm", title: t("common.rename"), onClick: (e) => { e.stopPropagation(); renameLayout(l, render); } }),
            btn({ icon: "trash", kind: "ghost", size: "sm", title: t("common.delete"), onClick: (e) => { e.stopPropagation(); deleteLayout(l, render); } })),
          el("div", { class: "row muted", style: { fontSize: "12px" } }, el("span", { class: "badge" }, l.grid + "×" + l.grid), t("layout.cam_count", { n: l.cameras.length })));
        return card;
      })));
    }
    function newLayout() {
      const name = el("input", { class: "input", maxlength: "80" });
      const grid = el("select", { class: "select" }, [1, 2, 3, 4].map((n) => el("option", { value: n, selected: n === 2 }, n + "×" + n)));
      CVMS.modal({
        title: t("layout.new"), body: el("div", null, CVMS.field(t("col.name"), name), CVMS.field(t("layout.grid"), grid)),
        actions: [{ label: t("common.cancel") }, {
          label: t("common.create"), kind: "primary", onClick: async () => {
            if (!name.value.trim()) throw new Error(t("err.name_required"));
            const l = await api("/api/layouts", { method: "POST", body: { name: name.value.trim(), grid: +grid.value, cameras: [] } });
            S.layouts.push(l);
            CVMS.shell.renderNav();
            CVMS.router.go("/layout/" + l.id);
          },
        }],
      });
    }
    S.refresh = render;
    render();
  }

  /* ================================================================ admin: clients */
  function clientsPage() {
    const c = page(t("nav.manage_clients"), t("clients.sub"));
    let tab = CVMS.store.get("cvms.clients.tab") || "all";
    const open = new Set();
    const tabs = el("div", { class: "tabs" });
    const box = el("div", { class: "card" });
    const ls = { q: "", page: 1 };
    const tools = el("div", { class: "toolbar" }, CVMS.searchBox("", (v) => { ls.q = v; ls.page = 1; render(); }, { placeholder: t("clients.search_ph"), width: "280px" }));
    c.append(tabs, tools, box);

    function render() {
      const counts = { all: S.clients.length, pending: 0, approved: 0, blocked: 0 };
      S.clients.forEach((x) => { counts[x.status] = (counts[x.status] || 0) + 1; });
      if (tab !== "all" && !counts[tab] && tab !== "approved") tab = "all";
      CVMS.clear(tabs).append(...["all", "pending", "approved", "blocked"].map((k) => {
        const b = el("button", { class: "tab" + (tab === k ? " active" : ""), onclick: () => { tab = k; CVMS.store.set("cvms.clients.tab", k); render(); } }, t("clients.tab_" + k) + " (" + (counts[k] || 0) + ")");
        return b;
      }));
      const byTab = S.clients.filter((x) => tab === "all" || x.status === tab);
      const needle = ls.q.toLowerCase();
      const filtered = byTab.filter((x) => !needle || [x.name, x.hostname, x.ip, x.os].some((v) => (v || "").toLowerCase().includes(needle)) ||
        x.cameras.some((k) => k.name.toLowerCase().includes(needle) || (k.host || "").includes(needle)));
      // pending first, then offline, then by name
      const rank = (x) => (x.status === "pending" ? 0 : x.online ? 2 : 1);
      filtered.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
      const pg = CVMS.paginate(filtered, ls.page, 50);
      ls.page = pg.page;
      const list = pg.items;
      CVMS.clear(box);
      if (!list.length) {
        box.append(byTab.length ? CVMS.emptyState("search", t("common.no_match")) : CVMS.emptyState("server", t("clients.empty"), t("clients.empty_text")));
        return;
      }
      const tbody = el("tbody");
      list.forEach((x) => {
        const isOpen = open.has(x.id);
        const row = el("tr", { class: "client-row" + (isOpen ? " open" : "") },
          el("td", { onclick: () => { if (open.has(x.id)) open.delete(x.id); else open.add(x.id); render(); } },
            el("div", { class: "row" }, el("span", { class: "expander" }, icon("right")), el("span", { class: "dot " + (x.online ? "ok" : "off") }),
              el("div", null, el("b", null, x.name), el("div", { class: "dim", style: { fontSize: "11px" } }, x.hostname + (x.ip ? " · " + x.ip : ""))))),
          el("td", null, statusBadge(x.status)),
          el("td", { class: "muted" }, (x.os || "—") + (x.version ? " · v" + x.version : "")),
          el("td", null, x.cameras.length),
          el("td", { class: "muted" }, x.online ? t("status.now") : fmt.ago(x.last_seen)),
          el("td", { class: "actions" },
            x.status !== "approved" ? btn({ label: t("clients.approve"), icon: "check", kind: "ok", size: "sm", onClick: () => act(x, "approve") }) : null,
            x.status !== "blocked" ? btn({ label: t("clients.block"), icon: "ban", size: "sm", onClick: () => act(x, "block") }) : null,
            btn({ icon: "edit", size: "sm", title: t("common.rename"), onClick: () => renameClient(x) }),
            btn({ icon: "trash", kind: "danger", size: "sm", title: t("common.delete"), onClick: () => act(x, "delete") })));
        tbody.append(row);
        if (isOpen) {
          tbody.append(el("tr", { class: "detail-row" }, el("td", { colspan: "6" }, el("div", { class: "cam-rows" },
            x.cameras.length ? x.cameras.map((cam) => el("div", { class: "cam-row" },
              el("span", { class: "dot " + (cam.online ? "ok" : "off") }),
              el("div", { class: "grow" }, el("b", null, cam.name), el("span", { class: "meta" }, [cam.display_name ? t("cam.orig") + ": " + cam.orig_name : null, cam.host, cam.model].filter(Boolean).join(" · "))),
              cam.location ? el("span", { class: "badge" }, icon("pin"), cam.location) : null,
              streamBadges(t("cam.main"), cam.main), streamBadges(t("cam.sub"), cam.sub),
              x.status === "approved" ? btn({ icon: "link", size: "sm", title: t("rtsp.title"), onClick: () => rtspDialog(cam) }) : null,
              btn({ icon: "edit", size: "sm", title: t("common.edit"), onClick: () => editCamera(cam) }))) :
              el("div", { class: "cam-row muted" }, t("clients.no_cameras"))))));
        }
      });
      box.append(el("div", { class: "table-wrap" }, el("table", { class: "table" },
        el("thead", null, el("tr", null, el("th", null, t("col.name")), el("th", null, t("col.status")), el("th", null, t("col.system")), el("th", null, t("col.cameras")), el("th", null, t("col.last_seen")), el("th"))),
        tbody)));
      if (pg.pages > 1) box.append(el("div", { class: "card-body row", style: { justifyContent: "space-between" } }, el("span", { class: "muted" }, t("audit.total", { n: pg.total })), CVMS.pager(pg.page, pg.pages, (p) => { ls.page = p; render(); })));
      box.querySelectorAll(".cam-row .badge svg").forEach((s) => { s.style.width = "11px"; s.style.height = "11px"; });
    }

    function streamBadges(label, s) {
      if (!s || !s.available) return null;
      return el("span", { class: "row", style: { gap: "4px" } }, el("span", { class: "dim", style: { fontSize: "11px" } }, label), CVMS.codecBadge(s.codec), s.width ? el("span", { class: "badge" }, fmt.res(s.width, s.height)) : null);
    }

    async function act(x, action) {
      if (action === "delete" && !(await CVMS.confirm(t("common.delete"), t("clients.delete_confirm", { name: x.name })))) return;
      if (action === "block" && !(await CVMS.confirm(t("clients.block"), t("clients.block_confirm", { name: x.name }), "danger"))) return;
      try {
        await api("/api/clients/" + x.id + (action === "delete" ? "" : "/" + action), { method: action === "delete" ? "DELETE" : "POST" });
        CVMS.toast(t("clients.done_" + action), "ok");
        await refreshData();
      } catch (e) { CVMS.err(e); }
    }

    function renameClient(x) {
      const name = el("input", { class: "input", value: x.name, maxlength: "100" });
      CVMS.modal({
        title: t("common.rename"), body: CVMS.field(t("col.name"), name),
        actions: [{ label: t("common.cancel") }, { label: t("common.save"), kind: "primary", onClick: async () => { await api("/api/clients/" + x.id, { method: "PUT", body: { name: name.value } }); await refreshData(); } }],
      });
    }

    S.refresh = render;
    S.onStatus = render;
    render();
  }

  function statusBadge(status) {
    const cls = { approved: "badge-ok", pending: "badge-warn", blocked: "badge-danger" }[status] || "";
    return el("span", { class: "badge badge-dot " + cls }, t("clients.status_" + status));
  }

  function editCamera(cam) {
    const name = el("input", { class: "input", value: cam.display_name || "", placeholder: cam.orig_name, maxlength: "100" });
    const locs = [...new Set(S.cams.map((k) => k.location).filter(Boolean))];
    const loc = el("input", { class: "input", value: cam.location || "", list: "cvms-locs", maxlength: "100" });
    CVMS.modal({
      title: t("cam.edit"),
      body: el("div", null,
        CVMS.field(t("cam.display_name"), name, t("cam.display_hint", { name: cam.orig_name })),
        CVMS.field(t("cam.location"), loc, t("cam.location_hint")),
        el("datalist", { id: "cvms-locs" }, locs.map((l) => el("option", { value: l })))),
      actions: [{ label: t("common.cancel") }, {
        label: t("common.save"), kind: "primary", onClick: async () => {
          await api("/api/cameras/" + cam.id, { method: "PUT", body: { display_name: name.value, location: loc.value } });
          await refreshData();
        },
      }],
    });
  }

  // navigator.clipboard exists only on https and localhost
  async function copyText(text) {
    if (navigator.clipboard) await navigator.clipboard.writeText(text);
    else {
      const a = el("textarea", { value: text });
      document.body.appendChild(a);
      a.value = text;
      a.select();
      const ok = document.execCommand("copy");
      a.remove();
      if (!ok) return;
    }
    CVMS.toast(t("rtsp.copied"), "ok");
  }

  function randomPassword() {
    return Array.from(crypto.getRandomValues(new Uint8Array(8)), (b) => b.toString(16).padStart(2, "0")).join("");
  }

  // RTSP login of one camera, for external services
  async function rtspDialog(cam) {
    let cfg;
    try { cfg = await api("/api/cameras/" + cam.id + "/rtsp"); } catch (e) { return CVMS.err(e); }
    const enabled = el("input", { type: "checkbox", checked: cfg.enabled });
    const user = el("input", { class: "input", value: cfg.username, maxlength: "32", autocomplete: "off", spellcheck: "false" });
    const pass = el("input", { class: "input", value: cfg.password, maxlength: "64", autocomplete: "off", spellcheck: "false" });
    const regen = btn({ icon: "refresh", title: t("rtsp.new_password"), onClick: () => { pass.value = randomPassword(); links(); } });
    const profiles = cam.sub && cam.sub.available ? ["main", "sub"] : ["main"];
    const rows = profiles.map((profile) => {
      const url = el("input", { class: "input grow", readonly: true });
      const copy = btn({ label: t("rtsp.copy"), size: "sm", onClick: () => copyText(url.value).catch(CVMS.err) });
      return { profile, url, field: CVMS.field(t("cam." + profile), el("div", { class: "row" }, url, copy)) };
    });
    function links() {
      rows.forEach((r) => { r.url.value = "rtsp://" + user.value + ":" + pass.value + "@" + location.hostname + ":" + cfg.port + "/cam/" + cam.id + "/" + r.profile; });
    }
    user.oninput = pass.oninput = links;
    links();
    CVMS.modal({
      title: t("rtsp.title") + " · " + cam.name,
      wide: true,
      body: el("div", null,
        cfg.running ? null : el("p", { class: "badge badge-warn" }, t("rtsp.not_running")),
        el("div", { class: "field" }, el("label", { class: "check" }, enabled, t("rtsp.enable"))),
        CVMS.field(t("rtsp.username"), user),
        CVMS.field(t("rtsp.password"), el("div", { class: "row" }, pass, regen), t("rtsp.password_hint")),
        rows.map((r) => r.field)),
      actions: [{ label: t("common.cancel") }, {
        label: t("common.save"), kind: "primary", onClick: async () => {
          await api("/api/cameras/" + cam.id + "/rtsp", { method: "PUT", body: { enabled: enabled.checked, username: user.value, password: pass.value } });
          CVMS.toast(t("rtsp.saved"), "ok");
        },
      }],
    });
  }

  /* ================================================================ admin: users */
  // viewer_idle_minutes: null = server default, 0 = never, n = minutes
  const idleText = (v) => v === 0 ? t("users.idle_never") : t("time.minutes", { n: v });
  const idleDefaultText = (def) => t("users.idle_default", { v: def ? idleText(def) : t("users.idle_never") });
  const idleCell = (v, def) => v == null ? el("span", { class: "dim" }, idleDefaultText(def)) : el("span", { class: "badge" }, idleText(v));
  const clientName = (id) => { const x = S.clients.find((k) => k.id === id); return x ? x.name : "#" + id; };

  /* Short "what can this user see" summary for one client. */
  function accessCount(a) {
    const x = S.clients.find((k) => k.id === a.client_id);
    const total = x ? x.cameras.length : 0;
    if (a.all) return { all: true, n: total, total };
    const ids = new Set(a.cameras);
    return { all: false, n: x ? x.cameras.filter((k) => ids.has(k.id)).length : a.cameras.length, total };
  }

  function usersPage() {
    const c = page(t("nav.users"), t("users.sub"));
    let users = [];
    let idleDefault = 0;
    CVMS.shell.setActions(btn({ label: t("users.new"), icon: "plus", kind: "primary", onClick: () => editUserModal(null, idleDefault, (u) => CVMS.router.go("/admin/users/" + u.id)) }));
    const box = el("div", { class: "card" }, CVMS.loading());
    c.append(box);

    async function load() {
      try {
        const [list, info] = await Promise.all([api("/api/users"), api("/api/info").catch(() => ({}))]);
        users = list;
        idleDefault = info.viewer_idle_default || 0;
        render();
      } catch (e) { CVMS.err(e); }
    }
    function accessCell(u) {
      if (u.role === "admin") return el("span", { class: "muted" }, t("users.all_clients"));
      const acc = u.access || [];
      if (!acc.length) return el("span", { class: "dim" }, t("users.no_clients"));
      return el("div", { class: "chip-list" },
        acc.slice(0, 4).map((a) => {
          const n = accessCount(a);
          return el("span", { class: "badge" + (n.all ? "" : " badge-warn"), title: n.all ? t("users.all_cameras") : t("users.some_cameras", n) },
            clientName(a.client_id), n.all ? null : el("span", { class: "acc-frac" }, n.n + "/" + n.total));
        }),
        acc.length > 4 ? el("span", { class: "badge" }, "+" + (acc.length - 4)) : null);
    }
    function render() {
      CVMS.clear(box);
      const stop = (e) => e.stopPropagation();
      box.append(el("div", { class: "table-wrap" }, el("table", { class: "table" },
        el("thead", null, el("tr", null, el("th", null, t("auth.username")), el("th", null, t("users.role")), el("th", null, t("col.status")), el("th", null, t("users.clients")), el("th", null, t("users.idle")), el("th", null, t("users.last_login")), el("th"))),
        el("tbody", null, users.map((u) => el("tr", { class: "user-row", title: t("users.open"), onclick: () => CVMS.router.go("/admin/users/" + u.id) },
          el("td", null, el("div", { class: "row" }, el("span", { class: "avatar" }, u.username.slice(0, 2)), el("b", null, u.username), u.id === S.me.id ? el("span", { class: "badge" }, t("users.you")) : null)),
          el("td", null, el("span", { class: "badge " + (u.role === "admin" ? "badge-info" : "") }, t("role." + u.role))),
          el("td", null, u.disabled ? el("span", { class: "badge badge-danger badge-dot" }, t("users.disabled")) : el("span", { class: "badge badge-ok badge-dot" }, t("users.active"))),
          el("td", null, accessCell(u)),
          el("td", { style: { whiteSpace: "nowrap" } }, idleCell(u.viewer_idle_minutes, idleDefault)),
          el("td", { class: "muted" }, u.last_login ? fmt.ago(u.last_login) : "—"),
          el("td", { class: "actions", onclick: stop },
            btn({ icon: "edit", size: "sm", title: t("common.edit"), onClick: () => editUserModal(u, idleDefault, load) }),
            u.id !== S.me.id ? btn({ icon: "trash", kind: "danger", size: "sm", title: t("common.delete"), onClick: () => deleteUser(u, load) }) : null,
            el("span", { class: "row-go" }, icon("right"))))))))); 
    }

    S.refresh = () => { if (users.length) render(); };
    load();
  }

  /* Create or edit a user's profile. Access is edited on the user page. */
  function editUserModal(u, idleDefault, onSaved) {
    const isNew = !u;
    const uname = el("input", { class: "input", value: u ? u.username : "", disabled: !isNew, autocomplete: "off", maxlength: "32" });
    const pw = el("input", { class: "input", type: "password", autocomplete: "new-password", placeholder: isNew ? "" : t("users.pw_keep") });
    const role = el("select", { class: "select" }, ["user", "admin"].map((r) => el("option", { value: r, selected: (u ? u.role : "user") === r }, t("role." + r))));
    const disabled = el("input", { type: "checkbox", checked: u ? u.disabled : false });
    const idleCur = u ? u.viewer_idle_minutes : null;
    const idlePresets = [5, 10, 15, 30, 60, 120];
    const idleInitial = idleCur == null ? "default" : idleCur === 0 ? "never" : idlePresets.includes(idleCur) ? String(idleCur) : "custom";
    const idleSel = el("select", { class: "select" },
      el("option", { value: "default", selected: idleInitial === "default" }, idleDefaultText(idleDefault)),
      el("option", { value: "never", selected: idleInitial === "never" }, t("users.idle_never")),
      idlePresets.map((n) => el("option", { value: String(n), selected: idleInitial === String(n) }, t("time.minutes", { n }))),
      el("option", { value: "custom", selected: idleInitial === "custom" }, t("users.idle_custom")));
    const idleNum = el("input", { class: "input", type: "number", min: "1", max: "1440", step: "1", value: idleInitial === "custom" ? String(idleCur) : "", placeholder: t("users.idle_minutes_ph") });
    const syncIdle = () => { idleNum.style.display = idleSel.value === "custom" ? "" : "none"; };
    idleSel.onchange = () => { syncIdle(); if (idleSel.value === "custom") idleNum.focus(); };
    syncIdle();
    const idleValue = () => {
      const v = idleSel.value;
      if (v === "default") return null;
      if (v === "never") return 0;
      const n = Number(v === "custom" ? idleNum.value : v);
      if (!Number.isInteger(n) || n < 1 || n > 1440) throw new Error(t("users.idle_invalid"));
      return n;
    };
    CVMS.modal({
      title: isNew ? t("users.new") : t("users.edit", { name: u.username }),
      body: el("div", null,
        el("div", { class: "form-row" }, CVMS.field(t("auth.username"), uname), CVMS.field(t("users.role"), role)),
        CVMS.field(isNew ? t("auth.password") : t("users.new_password"), pw, t("auth.password_hint")),
        CVMS.field(t("users.idle"), el("div", { class: "row" }, idleSel, idleNum), t("users.idle_hint")),
        !isNew ? el("div", { class: "field" }, el("label", { class: "check" }, disabled, t("users.disable"))) : null,
        isNew ? el("div", { class: "notice info" }, icon("info"), el("span", null, t("users.create_hint"))) : null),
      actions: [{ label: t("common.cancel") }, {
        label: isNew ? t("common.create") : t("common.save"), kind: "primary", onClick: async () => {
          const body = { username: uname.value.trim(), password: pw.value, role: role.value, disabled: disabled.checked, viewer_idle_minutes: idleValue() };
          let res;
          if (isNew) res = await api("/api/users", { method: "POST", body });
          else await api("/api/users/" + u.id, { method: "PUT", body });
          CVMS.toast(t("users.saved"), "ok");
          if (onSaved) onSaved(res || u);
        },
      }],
    });
  }

  async function deleteUser(u, done) {
    if (!(await CVMS.confirm(t("common.delete"), t("users.delete_confirm", { name: u.username })))) return;
    try { await api("/api/users/" + u.id, { method: "DELETE" }); done(); } catch (e) { CVMS.err(e); }
  }

  /* ================================================================ admin: one user */
  function userPage(id) {
    const c = page(t("nav.users"), t("users.detail_sub"));
    const back = btn({ label: t("nav.users"), icon: "left", kind: "ghost", onClick: () => CVMS.router.go("/admin/users") });
    CVMS.shell.setActions(back);
    const profileBox = el("div", { class: "card user-hero" });
    const accessBox = el("div", { class: "card" });
    const saveBar = el("div", { class: "save-bar" });
    c.append(el("div", { class: "user-page" }, profileBox, accessBox, saveBar));
    profileBox.append(CVMS.loading());

    let user = null;
    let idleDefault = 0;
    // draft: client id -> { all, cams: Set } ; saved = JSON of the stored state
    let draft = new Map();
    let saved = "";
    const open = new Set();
    const camQ = new Map(); // per-client camera search
    let q = "";

    const snapshot = () => JSON.stringify([...draft.entries()].sort((a, b) => a[0] - b[0]).map(([k, v]) => [k, v.all, v.all ? [] : [...v.cams].sort((x, y) => x - y)]));
    const dirty = () => snapshot() !== saved;
    const onUnload = (e) => { if (user && dirty()) { e.preventDefault(); e.returnValue = ""; } };
    window.addEventListener("beforeunload", onUnload);
    S.cleanup = () => {
      window.removeEventListener("beforeunload", onUnload);
      if (io) io.disconnect();
      thumbs.forEach((u) => { if (u) URL.revokeObjectURL(u); });
      thumbs.clear();
      thumbWait.length = 0;
      user = null;
    };

    function setUser(u) {
      user = u;
      draft = new Map((u.access || []).map((a) => [a.client_id, { all: a.all, cams: new Set(a.cameras) }]));
      saved = snapshot();
    }

    async function load() {
      try {
        const [u, info] = await Promise.all([api("/api/users/" + id), api("/api/info").catch(() => ({}))]);
        idleDefault = info.viewer_idle_default || 0;
        setUser(u);
        render();
      } catch (e) {
        CVMS.clear(profileBox).append(CVMS.emptyState("user", t("users.not_found"), e.message));
        accessBox.remove();
      }
    }

    function render() {
      if (!user) return;
      CVMS.shell.setTitle(user.username, t("users.detail_sub"));
      renderProfile();
      renderAccess();
      renderSaveBar();
    }

    /* ---------- profile */
    function renderProfile() {
      const u = user;
      const totals = summary();
      CVMS.clear(profileBox).append(
        el("div", { class: "user-hero-main" },
          el("div", { class: "avatar avatar-lg" }, u.username.slice(0, 2)),
          el("div", { class: "grow" },
            el("div", { class: "user-hero-name" }, u.username, u.id === S.me.id ? el("span", { class: "badge" }, t("users.you")) : null),
            el("div", { class: "row", style: { gap: "6px", flexWrap: "wrap", marginTop: "6px" } },
              el("span", { class: "badge " + (u.role === "admin" ? "badge-info" : "") }, icon(u.role === "admin" ? "shield" : "user"), t("role." + u.role)),
              u.disabled ? el("span", { class: "badge badge-danger badge-dot" }, t("users.disabled")) : el("span", { class: "badge badge-ok badge-dot" }, t("users.active")),
              u.must_change ? el("span", { class: "badge badge-warn" }, t("users.must_change")) : null)),
          el("div", { class: "user-hero-actions" },
            btn({ label: t("common.edit"), icon: "edit", onClick: () => editUserModal(u, idleDefault, reloadProfile) }),
            u.id !== S.me.id ? btn({ icon: "trash", kind: "danger", title: t("common.delete"), onClick: () => deleteUser(u, () => CVMS.router.go("/admin/users")) }) : null)),
        el("div", { class: "user-facts" },
          fact("clock", t("users.last_login"), u.last_login ? fmt.ago(u.last_login) : "—"),
          fact("plus", t("users.created"), u.created_at ? new Date(u.created_at).toLocaleDateString() : "—"),
          fact("pause", t("users.idle"), u.viewer_idle_minutes == null ? idleDefaultText(idleDefault) : idleText(u.viewer_idle_minutes)),
          u.role === "admin" ? fact("server", t("users.clients"), t("users.all_clients")) :
            fact("camera", t("users.access_title"), t("users.access_sum", { c: totals.clients, n: totals.cams }))));
    }
    function fact(ic, label, value) {
      return el("div", { class: "user-fact" }, el("span", { class: "user-fact-icon" }, icon(ic)), el("div", null, el("div", { class: "user-fact-label" }, label), el("div", { class: "user-fact-value" }, value)));
    }
    async function reloadProfile() {
      try {
        const u = await api("/api/users/" + id);
        // keep unsaved access edits
        const keep = dirty() ? draft : null;
        setUser(u);
        if (keep) draft = keep;
        render();
      } catch (e) { CVMS.err(e); }
    }

    function summary() {
      let cams = 0;
      draft.forEach((v, cid) => {
        const x = S.clients.find((k) => k.id === cid);
        if (!x) return;
        cams += v.all ? x.cameras.length : x.cameras.filter((k) => v.cams.has(k.id)).length;
      });
      return { clients: draft.size, cams };
    }

    /* ---------- access */
    function renderAccess() {
      if (io) io.disconnect(); // the whole list is rebuilt below
      CVMS.clear(accessBox);
      if (user.role === "admin") {
        accessBox.append(el("div", { class: "card-body" }, el("div", { class: "notice info", style: { margin: 0 } }, icon("shield"), el("span", null, t("users.admin_access")))));
        return;
      }
      const totals = summary();
      const granted = [...draft.keys()].map((cid) => S.clients.find((k) => k.id === cid) || { id: cid, name: "#" + cid, cameras: [], status: "deleted" })
        .sort((a, b) => a.name.localeCompare(b.name));
      const addable = S.clients.filter((x) => x.status === "approved" && !draft.has(x.id));
      accessBox.append(el("div", { class: "card-head" },
        el("div", null, el("h3", { class: "card-title" }, t("users.access_title")), el("p", { class: "card-sub" }, t("users.access_sum", { c: totals.clients, n: totals.cams }))),
        el("div", { class: "row" },
          granted.length > 5 ? CVMS.searchBox(q, (v) => { q = v; renderAccess(); }, { width: "200px", placeholder: t("clients.search_ph") }) : null,
          btn({ label: t("users.add_client"), icon: "plus", kind: "primary", disabled: !addable.length, title: addable.length ? null : t("users.all_added"), onClick: () => addClientsModal(addable) }))));
      const body = el("div", { class: "card-body acc-list" });
      accessBox.append(body);
      if (!granted.length) {
        body.append(CVMS.emptyState("shield", t("users.no_access"), t("users.no_access_text"),
          addable.length ? btn({ label: t("users.add_client"), icon: "plus", kind: "primary", onClick: () => addClientsModal(addable) }) : null));
        return;
      }
      const needle = q.toLowerCase();
      const shown = granted.filter((x) => !needle || x.name.toLowerCase().includes(needle) || (x.hostname || "").toLowerCase().includes(needle));
      if (!shown.length) body.append(CVMS.emptyState("search", t("common.no_match")));
      shown.forEach((x) => body.append(clientPanel(x)));
    }

    function clientPanel(x) {
      const d = draft.get(x.id);
      const cams = x.cameras;
      const isOpen = open.has(x.id);
      const picked = d.all ? cams.length : cams.filter((k) => d.cams.has(k.id)).length;
      const empty = !d.all && picked === 0;
      const toggleOpen = () => { if (open.has(x.id)) open.delete(x.id); else open.add(x.id); renderAccess(); };
      const sw = CVMS.toggle(d.all, (on) => {
        d.all = on;
        if (!on) { d.cams = new Set(cams.map((k) => k.id)); open.add(x.id); }
        changed();
      }, { label: t("users.all_cameras") });
      const stop = (e) => e.stopPropagation();
      const head = el("div", { class: "acc-head", onclick: toggleOpen },
        el("span", { class: "acc-chevron" }, icon("right")),
        el("span", { class: "dot " + (x.online ? "ok" : "off") }),
        el("div", { class: "grow acc-title" },
          el("div", { class: "acc-name" }, x.name, x.status !== "approved" ? statusBadgeAny(x.status) : null),
          el("div", { class: "acc-meta" }, [x.hostname, x.ip].filter(Boolean).join(" · ") || t("layout.cam_count", { n: cams.length }))),
        el("div", { class: "acc-progress", title: d.all ? t("users.all_cameras_hint") : null },
          el("span", { class: "badge " + (d.all ? "badge-accent" : empty ? "badge-danger" : "badge-warn") },
            d.all ? t("users.cams_all_badge", { n: cams.length }) : t("users.some_cameras", { n: picked, total: cams.length })),
          el("div", { class: "acc-bar" }, el("span", { style: { width: (cams.length ? Math.round(picked * 100 / cams.length) : 0) + "%" } }))),
        el("div", { class: "acc-switch", onclick: stop }, sw),
        el("div", { onclick: stop }, btn({ icon: "x", kind: "ghost", size: "sm", title: t("users.remove_client"), onClick: () => { draft.delete(x.id); open.delete(x.id); changed(); } })));
      const panel = el("div", { class: "acc-client" + (isOpen ? " open" : "") + (empty ? " invalid" : ""), "data-client": x.id }, head);
      if (isOpen) panel.append(cameraPicker(x, d));
      return panel;
    }

    function cameraPicker(x, d) {
      const wrap = el("div", { class: "acc-body" });
      if (!x.cameras.length) {
        wrap.append(el("div", { class: "dim", style: { padding: "4px 2px" } }, t("clients.no_cameras")));
        return wrap;
      }
      const cq = (camQ.get(x.id) || "").toLowerCase();
      const cams = x.cameras.filter((k) => !cq || k.name.toLowerCase().includes(cq) || (k.location || "").toLowerCase().includes(cq) || (k.model || "").toLowerCase().includes(cq));
      const isOn = (k) => d.all || d.cams.has(k.id);
      // leaving "all" keeps every camera except the one clicked
      const ensureSelectMode = () => { if (d.all) { d.all = false; d.cams = new Set(x.cameras.map((k) => k.id)); } };
      const setMany = (on) => { ensureSelectMode(); cams.forEach((k) => (on ? d.cams.add(k.id) : d.cams.delete(k.id))); changed(); };
      wrap.append(...[
        d.all ? el("div", { class: "acc-hint" }, icon("info"), el("span", null, t("users.all_cameras_hint"))) : null,
        el("div", { class: "acc-tools" },
          x.cameras.length > 6 ? CVMS.searchBox(camQ.get(x.id) || "", (v) => { camQ.set(x.id, v); renderAccess(); focusSearch(x.id); }, { width: "220px", placeholder: t("users.cams_search"), delay: 150 }) : null,
          btn({ label: t("common.select_all"), icon: "check", size: "sm", onClick: () => setMany(true) }),
          btn({ label: t("users.clear_selection"), size: "sm", onClick: () => setMany(false) }),
          el("span", { class: "grow" }),
          el("span", { class: "muted", style: { fontSize: "12px" } }, t("users.some_cameras", { n: x.cameras.filter(isOn).length, total: x.cameras.length }))),
        cams.length ? el("div", { class: "cam-picks" }, cams.map((k) => {
          const on = isOn(k);
          const toggle = () => { ensureSelectMode(); if (d.cams.has(k.id)) d.cams.delete(k.id); else d.cams.add(k.id); changed(); };
          const meta = [k.location, k.host, k.model].filter(Boolean).join(" · ") || (k.online ? t("status.online") : t("status.offline"));
          return el("div", {
            class: "cam-pick" + (on ? " on" : ""), role: "checkbox", tabindex: "0", "aria-checked": on ? "true" : "false", title: k.name,
            onclick: toggle,
            onkeydown: (e) => { if (e.key === " " || e.key === "Enter") { e.preventDefault(); toggle(); } },
          },
          camThumb(k),
          el("span", { class: "cam-pick-check" }, icon("check")),
          el("button", { type: "button", class: "cam-pick-zoom", title: t("users.preview"), onclick: (e) => { e.stopPropagation(); previewCamera(k, x, d, toggle); } }, icon("maximize")),
          el("span", { class: "cam-pick-text" },
            el("span", { class: "cam-pick-name" }, k.name),
            el("span", { class: "cam-pick-meta" }, el("span", { class: "dot " + (k.online ? "ok" : "off") }), meta)));
        })) : el("div", { class: "dim" }, t("common.no_match"))].filter(Boolean));
      return wrap;
    }
    /* ---------- camera previews: lazy, cached, at most 4 requests at a time */
    const thumbs = new Map(); // camera id -> object URL, or "" when unavailable
    const thumbWait = [];
    const thumbBusy = new Set();
    let thumbRunning = 0;
    const io = "IntersectionObserver" in window ? new IntersectionObserver((entries) => {
      entries.forEach((e) => { if (e.isIntersecting) { io.unobserve(e.target); queueThumb(+e.target.dataset.cam); } });
    }, { rootMargin: "200px" }) : null;
    function camThumb(k) {
      const box = el("span", { class: "cam-thumb", "data-cam": k.id }, el("span", { class: "cam-thumb-ph" }, icon("camera")));
      if (thumbs.has(k.id)) applyThumb(box, thumbs.get(k.id));
      else if (io) { box.classList.add("loading"); io.observe(box); }
      else queueThumb(k.id);
      return box;
    }
    function applyThumb(box, url) {
      box.classList.remove("loading");
      const old = box.querySelector("img");
      if (old) old.remove();
      if (url) { box.classList.remove("none"); box.append(el("img", { src: url, alt: "", draggable: "false" })); }
      else box.classList.add("none");
    }
    function queueThumb(id) {
      if (thumbs.has(id) || thumbBusy.has(id)) return;
      thumbBusy.add(id);
      thumbWait.push(id);
      pumpThumbs();
    }
    function pumpThumbs() {
      while (thumbRunning < 4 && thumbWait.length) {
        const id = thumbWait.shift();
        thumbRunning++;
        fetch("/api/cameras/" + id + "/snapshot?profile=sub&preview=1", { credentials: "same-origin" })
          .then((r) => (r.ok ? r.blob() : null))
          .catch(() => null)
          .then((b) => {
            if (!user) return; // page left
            setThumb(id, b ? URL.createObjectURL(b) : "");
          })
          .finally(() => { thumbRunning--; thumbBusy.delete(id); pumpThumbs(); });
      }
    }
    function setThumb(id, url) {
      const prev = thumbs.get(id);
      if (prev) URL.revokeObjectURL(prev);
      thumbs.set(id, url);
      accessBox.querySelectorAll('.cam-thumb[data-cam="' + id + '"]').forEach((b) => applyThumb(b, url));
    }

    /* Bigger, fresh picture of one camera, to tell similar cameras apart. */
    function previewCamera(k, x, d, toggle) {
      const on = d.all || d.cams.has(k.id);
      const img = el("img", { alt: "", class: "cam-preview-img" });
      const state = el("div", { class: "cam-preview-state" }, el("div", { class: "spinner" }));
      const stage = el("div", { class: "cam-preview" }, img, state);
      const cached = thumbs.get(k.id);
      if (cached) img.src = cached;
      let alive = true;
      fetch("/api/cameras/" + k.id + "/snapshot?profile=sub", { credentials: "same-origin" })
        .then((r) => (r.ok ? r.blob() : Promise.reject(new Error())))
        .then((b) => {
          if (!alive) return;
          const url = URL.createObjectURL(b);
          setThumb(k.id, url);
          img.src = url;
          state.remove();
        })
        .catch(() => {
          if (!alive) return;
          CVMS.clear(state).append(icon("camera"), el("div", null, cached ? t("users.preview_stale") : t("users.no_preview")));
          state.classList.add(cached ? "stale" : "none");
        });
      CVMS.modal({
        title: k.name,
        wide: true,
        onClose: () => { alive = false; },
        body: el("div", null, stage,
          el("div", { class: "cam-preview-meta" },
            el("span", { class: "badge " + (k.online ? "badge-ok" : "badge-danger") + " badge-dot" }, k.online ? t("status.online") : t("status.offline")),
            el("span", { class: "badge" }, icon("server"), x.name),
            k.location ? el("span", { class: "badge" }, icon("pin"), k.location) : null,
            k.host ? el("span", { class: "badge badge-codec" }, k.host) : null,
            k.model ? el("span", { class: "badge" }, k.model) : null,
            k.display_name && k.orig_name !== k.name ? el("span", { class: "dim" }, t("cam.orig") + ": " + k.orig_name) : null)),
        actions: [{ label: t("common.close") }, { label: on ? t("users.unselect_cam") : t("users.select_cam"), kind: on ? "danger" : "primary", icon: on ? "x" : "check", onClick: toggle }],
      });
    }

    function focusSearch(cid) {
      const inp = accessBox.querySelector('[data-client="' + cid + '"] .acc-tools input');
      if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); }
    }

    function addClientsModal(addable) {
      const chosen = new Set();
      let mq = "";
      const list = el("div", { class: "add-clients" });
      const addBtnLabel = el("span");
      function renderList() {
        CVMS.clear(list);
        const needle = mq.toLowerCase();
        const rows = addable.filter((x) => !needle || x.name.toLowerCase().includes(needle) || (x.hostname || "").toLowerCase().includes(needle) || x.cameras.some((k) => k.name.toLowerCase().includes(needle)));
        if (!rows.length) list.append(el("div", { class: "dim", style: { padding: "12px" } }, t("common.no_match")));
        rows.forEach((x) => {
          const on = chosen.has(x.id);
          list.append(el("button", { type: "button", class: "add-client" + (on ? " on" : ""), onclick: () => { if (on) chosen.delete(x.id); else chosen.add(x.id); renderList(); } },
            el("span", { class: "cam-pick-check" }, icon("check")),
            el("span", { class: "dot " + (x.online ? "ok" : "off") }),
            el("span", { class: "grow add-client-text" }, el("b", null, x.name), el("span", { class: "dim" }, [x.hostname, x.ip].filter(Boolean).join(" · "))),
            el("span", { class: "badge" }, icon("camera"), x.cameras.length)));
        });
        addBtnLabel.textContent = t("users.add_n", { n: chosen.size });
      }
      const allRow = addable.length > 1 ? el("div", { class: "list-tools" },
        addable.length > 6 ? CVMS.searchBox("", (v) => { mq = v; renderList(); }, { width: "100%", delay: 0, placeholder: t("clients.search_ph") }) : null,
        btn({ label: t("common.select_all"), size: "sm", onClick: () => { addable.forEach((x) => chosen.add(x.id)); renderList(); } }),
        btn({ label: t("users.clear_selection"), size: "sm", onClick: () => { chosen.clear(); renderList(); } })) : null;
      renderList();
      const m = CVMS.modal({
        title: t("users.add_client"),
        body: el("div", null, el("div", { class: "notice info" }, icon("info"), el("span", null, t("users.add_hint"))), allRow, list),
        actions: [{ label: t("common.cancel") }, {
          label: t("users.add_client"), kind: "primary", icon: "plus", onClick: () => {
            if (!chosen.size) throw new Error(t("users.pick_client"));
            chosen.forEach((cid) => draft.set(cid, { all: true, cams: new Set() }));
            if (chosen.size === 1) open.add([...chosen][0]);
            changed();
          },
        }],
      });
      // live count on the add button
      const addBtn = m.el.querySelector(".modal-foot .btn-primary span");
      if (addBtn) { addBtn.replaceWith(addBtnLabel); }
    }

    /* ---------- save */
    function changed() {
      renderAccess();
      renderProfile();
      renderSaveBar();
    }
    function renderSaveBar() {
      const d = user && user.role !== "admin" && dirty();
      saveBar.classList.toggle("show", !!d);
      CVMS.clear(saveBar);
      if (!d) return;
      saveBar.append(el("div", { class: "save-bar-inner" },
        icon("alert"), el("span", { class: "grow" }, t("users.unsaved")),
        btn({ label: t("common.cancel"), onClick: () => { setUser(user); renderAccess(); renderProfile(); renderSaveBar(); } }),
        btn({ label: t("common.save"), icon: "save", kind: "primary", onClick: save })));
    }
    async function save() {
      const bad = [...draft.entries()].find(([cid, v]) => {
        if (v.all) return false;
        const x = S.clients.find((k) => k.id === cid);
        return !(x ? x.cameras.some((k) => v.cams.has(k.id)) : v.cams.size);
      });
      if (bad) {
        open.add(bad[0]);
        renderAccess();
        const p = accessBox.querySelector('[data-client="' + bad[0] + '"]');
        if (p) p.scrollIntoView({ behavior: "smooth", block: "center" });
        return CVMS.toast(t("users.no_cams_selected", { name: clientName(bad[0]) }), "error");
      }
      const access = [...draft.entries()].map(([cid, v]) => ({ client_id: cid, all: v.all, cameras: v.all ? [] : [...v.cams] }));
      try {
        const u = await api("/api/users/" + id + "/access", { method: "PUT", body: { access } });
        setUser(u);
        render();
        CVMS.toast(t("users.access_saved"), "ok");
      } catch (e) { CVMS.err(e); }
    }

    // live updates must not steal focus from a search box being typed in
    const typing = () => { const a = document.activeElement; return a && a.tagName === "INPUT" && accessBox.contains(a); };
    S.refresh = () => { if (!typing()) render(); };
    S.onStatus = () => { if (user && !typing()) renderAccess(); };
    load();
  }

  function statusBadgeAny(status) {
    if (status === "deleted") return el("span", { class: "badge badge-danger" }, t("users.client_deleted"));
    return statusBadge(status);
  }

  /* ================================================================ admin: audit */
  function auditPage() {
    const c = page(t("nav.audit"), t("audit.sub"));
    const st = { q: "", action: "", user: "", from: "", to: "", page: 1, per: 50 };
    const filters = el("div", { class: "toolbar" });
    const box = el("div", { class: "card" });
    c.append(filters, box);
    let actions = [];
    let timer;

    function renderFilters() {
      const q = el("div", { class: "input-search" }, icon("search"), el("input", { class: "input", placeholder: t("common.search"), value: st.q }));
      q.querySelector("input").oninput = (e) => { st.q = e.target.value; st.page = 1; clearTimeout(timer); timer = setTimeout(load, 300); };
      const act = el("select", { class: "select", style: { width: "auto" } }, el("option", { value: "" }, t("audit.all_actions")), actions.map((a) => el("option", { value: a, selected: a === st.action }, actionLabel(a))));
      act.onchange = () => { st.action = act.value; st.page = 1; load(); };
      const user = el("input", { class: "input", placeholder: t("auth.username"), value: st.user, style: { width: "150px" } });
      user.onchange = () => { st.user = user.value.trim(); st.page = 1; load(); };
      const from = el("input", { class: "input", type: "date", value: st.from, style: { width: "auto" }, title: t("audit.from") });
      const to = el("input", { class: "input", type: "date", value: st.to, style: { width: "auto" }, title: t("audit.to") });
      from.onchange = () => { st.from = from.value; st.page = 1; load(); };
      to.onchange = () => { st.to = to.value; st.page = 1; load(); };
      CVMS.clear(filters).append(q, act, user, from, to, el("div", { class: "spacer" }), btn({ icon: "refresh", title: t("common.refresh"), onClick: load }));
    }

    function actionLabel(a) { const k = "audit." + a; const v = t(k); return v === k ? a : v; }

    async function load() {
      const p = new URLSearchParams({ limit: st.per, offset: (st.page - 1) * st.per });
      if (st.q) p.set("q", st.q);
      if (st.action) p.set("action", st.action);
      if (st.user) p.set("user", st.user);
      if (st.from) p.set("from", new Date(st.from + "T00:00:00").getTime());
      if (st.to) p.set("to", new Date(st.to + "T23:59:59").getTime());
      let res;
      try { res = await api("/api/audit?" + p); } catch (e) { return CVMS.err(e); }
      const firstLoad = !actions.length && res.actions.length;
      actions = res.actions;
      if (firstLoad) renderFilters();
      const pages = Math.max(1, Math.ceil(res.total / st.per));
      CVMS.clear(box);
      if (!res.rows.length) { box.append(CVMS.emptyState("list", t("audit.empty"))); return; }
      box.append(
        el("div", { class: "table-wrap" }, el("table", { class: "table" },
          el("thead", null, el("tr", null, el("th", null, t("audit.time")), el("th", null, t("auth.username")), el("th", null, "IP"), el("th", null, t("audit.action")), el("th", null, t("audit.target")), el("th", null, t("audit.details")))),
          el("tbody", null, res.rows.map((r) => el("tr", null,
            el("td", { class: "muted mono", style: { whiteSpace: "nowrap", fontSize: "12px" } }, fmt.date(r.ts)),
            el("td", null, r.username || el("span", { class: "dim" }, "—")),
            el("td", { class: "mono muted", style: { fontSize: "12px" } }, r.ip || "—"),
            el("td", null, el("span", { class: "badge " + actionClass(r.action) }, actionLabel(r.action))),
            el("td", null, r.target),
            el("td", { class: "muted" }, r.details)))))),
        el("div", { class: "card-body row", style: { justifyContent: "space-between" } }, el("span", { class: "muted" }, t("audit.total", { n: res.total })), CVMS.pager(st.page, pages, (pg) => { st.page = pg; load(); })));
    }

    function actionClass(a) {
      if (/failed|blocked|unauthorized|delete/.test(a)) return "badge-danger";
      if (/login|logout/.test(a)) return "badge-accent";
      if (/view/.test(a)) return "";
      return "badge-info";
    }

    renderFilters();
    load();
  }

  /* ================================================================ settings */
  async function settingsPage() {
    const c = page(t("nav.settings"));
    const lang = CVMS.shell.langSelect();
    lang.classList.remove("lang-select");
    lang.addEventListener("change", () => { api("/api/me/lang", { method: "PUT", body: { lang: lang.value } }).catch(() => {}); setTimeout(settingsPage, 50); });
    c.append(
      el("div", { class: "card" },
        el("div", { class: "card-head" }, el("div", null, el("h3", { class: "card-title" }, t("settings.profile")), el("p", { class: "card-sub" }, t("settings.profile_sub")))),
        el("div", { class: "card-body" },
          el("dl", { class: "kv" }, el("dt", null, t("auth.username")), el("dd", null, S.me.username), el("dt", null, t("users.role")), el("dd", null, t("role." + S.me.role))),
          el("div", { style: { maxWidth: "320px", marginTop: "16px" } }, CVMS.field(t("common.language"), lang)),
          )));
    if (S.me.role === "admin") {
      let info = {};
      try { info = await api("/api/info"); } catch (e) { /* ignore */ }
      c.append(el("div", { class: "card" },
        el("div", { class: "card-head" }, el("div", null, el("h3", { class: "card-title" }, t("settings.server")), el("p", { class: "card-sub" }, t("settings.server_sub")))),
        el("div", { class: "card-body" }, el("dl", { class: "kv" },
          el("dt", null, t("settings.version")), el("dd", { class: "mono" }, info.version || S.me.version),
          el("dt", null, t("settings.pipeline")), el("dd", null, info.pipeline ? el("span", { class: "badge " + (info.pipeline.hwaccel ? "badge-ok" : "badge-warn") }, info.pipeline.name) : "—"),
          el("dt", null, t("settings.h265_passthrough")), el("dd", null, el("span", { class: "badge " + (info.h265_passthrough === false ? "badge-warn" : "badge-ok") }, t(info.h265_passthrough === false ? "settings.passthrough_off" : "settings.passthrough_on"))),
          el("dt", null, t("settings.h265_fallback")), el("dd", null, t("settings.fallback_" + (info.h265_fallback || "server"))),
          el("dt", null, t("settings.live")), el("dd", null, info.live ? t("settings.live_value", { s: info.live.streams, v: info.live.viewers, t: info.live.transcodes, c: info.live.clients_connected }) : "—"),
          el("dt", null, t("settings.client_url")), el("dd", { class: "mono" }, location.protocol + "//" + location.host),
          el("dt", null, t("settings.idle_default")), el("dd", null, info.viewer_idle_default ? t("time.minutes", { n: info.viewer_idle_default }) : t("users.idle_never"))),
          el("p", { class: "muted", style: { margin: "14px 0 0", fontSize: "12px" } }, t("settings.config_hint")))));
      c.append(CVMS.autostartCard());
    }
  }

  main();
})();
