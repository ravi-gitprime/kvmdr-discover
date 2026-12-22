// KVMDR Discover pages. No inline code: the content security policy allows only this file.
(function () {
  "use strict";

  // Reading progress: poll until the read ends, then reload to show the result.
  var prog = document.getElementById("progress");
  if (prog) {
    var bar = prog.querySelector(".progress span");
    var stage = prog.querySelector(".stage");
    var tick = function () {
      fetch(prog.dataset.url, { credentials: "same-origin", cache: "no-store" })
        .then(function (r) { return r.json(); })
        .then(function (d) {
          if (d.status !== "reading") { location.reload(); return; }
          if (typeof d.pct === "number") { bar.style.width = Math.max(2, d.pct) + "%"; }
          if (d.stage) { stage.textContent = d.stage; }
          setTimeout(tick, 1000);
        })
        .catch(function () { setTimeout(tick, 3000); });
    };
    tick();
  }

  // Guests: filter, protect all or none of the shown rows, set a tier for them.
  var form = document.getElementById("guests");
  if (form) {
    var rows = Array.prototype.slice.call(form.querySelectorAll("tbody tr.guest"));
    var sites = Array.prototype.slice.call(form.querySelectorAll("tbody tr.site"));
    var shown = function () { return rows.filter(function (r) { return !r.hidden; }); };
    var count = document.getElementById("count");
    var fmt = function (s, a, b) {
      if (s.indexOf("%[") >= 0) { return s.replace("%[1]d", a).replace("%[2]d", b); }
      return s.replace("%d", a).replace("%d", b);
    };
    var recount = function () {
      var on = rows.filter(function (r) { return r.querySelector("input.protect").checked; }).length;
      count.textContent = fmt(count.dataset.text, on, rows.length);
    };
    document.getElementById("filter").addEventListener("input", function (e) {
      var q = e.target.value.trim().toLowerCase();
      rows.forEach(function (r) { r.hidden = q !== "" && r.dataset.search.indexOf(q) < 0; });
      // Discover for Migrator: a VM's notes row follows its VM row
      document.querySelectorAll("tr.vmnotes").forEach(function (n) { n.hidden = n.previousElementSibling.hidden; });
      // a site heading shows while any of its guests show
      sites.forEach(function (h) {
        var any = false;
        for (var n = h.nextElementSibling; n && !n.classList.contains("site"); n = n.nextElementSibling) {
          if (!n.hidden) { any = true; break; }
        }
        h.hidden = !any;
      });
    });
    var setAll = function (v) {
      shown().forEach(function (r) { r.querySelector("input.protect").checked = v; });
      recount();
    };
    document.getElementById("all").addEventListener("click", function () { setAll(true); });
    document.getElementById("none").addEventListener("click", function () { setAll(false); });
    var tierAll = document.getElementById("tierAll"); // Discover only; Discover for Migrator has no tiers
    if (tierAll) {
      tierAll.addEventListener("change", function (e) {
        if (!e.target.value) { return; }
        shown().forEach(function (r) { r.querySelector("select.tier").value = e.target.value; });
        e.target.value = "";
      });
    }
    form.addEventListener("change", function (e) {
      if (e.target.classList && e.target.classList.contains("protect")) { recount(); }
    });
  }

  // Add a cluster: show the token commands for the chosen role, and swap the token ID
  // with it while it still holds a default.
  var tokenID = document.getElementById("tokenID");
  if (tokenID) {
    var cmds = Array.prototype.slice.call(document.querySelectorAll(".cmd[data-role]"));
    var roles = Array.prototype.slice.call(document.querySelectorAll("input[name=role]"));
    roles.forEach(function (r) {
      r.addEventListener("change", function () {
        if (!r.checked) { return; }
        cmds.forEach(function (c) { c.hidden = c.dataset.role !== r.value; });
        var v = tokenID.value.trim();
        if (v === "" || v === tokenID.dataset.production || v === tokenID.dataset.dr) {
          tokenID.value = r.value === "dr" ? tokenID.dataset.dr : tokenID.dataset.production;
        }
      });
    });
  }

  // Questions: the repository's storage is picked when it exists now, typed when it is
  // planned; show the part for the chosen answer only.
  var repoSet = document.getElementById("repoSet");
  if (repoSet) {
    var states = Array.prototype.slice.call(repoSet.querySelectorAll("input[name=repo_state]"));
    var subs = Array.prototype.slice.call(repoSet.querySelectorAll(".sub[data-state]"));
    var showRepo = function () {
      var on = states.filter(function (x) { return x.checked; })[0];
      subs.forEach(function (d) { d.hidden = !on || d.dataset.state !== on.value; });
    };
    states.forEach(function (x) { x.addEventListener("change", showRepo); });
    showRepo();
  }

  // Questions: Select all ticks every listed rule; untick one and Select all goes off.
  var rulesAll = document.getElementById("rulesAll");
  if (rulesAll) {
    var rules = Array.prototype.slice.call(document.querySelectorAll("#rules input[name=compliance]"));
    rulesAll.addEventListener("change", function () {
      rules.forEach(function (c) { c.checked = rulesAll.checked; });
    });
    rules.forEach(function (c) {
      c.addEventListener("change", function () {
        rulesAll.checked = rules.every(function (x) { return x.checked; });
      });
    });
  }

  // Report: show the node list only when recovered guests run on production nodes.
  var rep = document.getElementById("report");
  if (rep) {
    var nodes = document.getElementById("nodes");
    rep.addEventListener("change", function (e) {
      if (e.target.name === "mode") { nodes.hidden = e.target.value !== "nodes"; }
    });
  }
})();
