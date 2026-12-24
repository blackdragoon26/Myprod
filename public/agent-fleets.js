/* Pure renderer and poller for agent fleet snapshots.
 *
 * Loads without touching the DOM. The dashboard uses:
 *   globalThis.AgentFleets.render(snapshot, now, view) -> string
 *   globalThis.AgentFleets.mount(options) -> { stop() }
 * Everything render emits is escaped, so hostile task ids, summaries and log
 * lines stay inert. Malformed snapshots degrade to a short "No agent fleet data"
 * block instead of throwing.
 */
(function () {
  "use strict";

  var STATUS_ORDER = [
    "running",
    "reviewing",
    "review_pending",
    "queued",
    "ready",
    "escalated",
    "rejected"
  ];
  var STALE_AFTER = 30;
  var RECENT_TASKS = 5;

  function isObject(value) {
    return typeof value === "object" && value !== null;
  }

  function isFiniteNumber(value) {
    return typeof value === "number" && Number.isFinite(value);
  }

  function text(value, fallback) {
    if (typeof value === "string") return value;
    if (isFiniteNumber(value)) return String(value);
    if (typeof value === "boolean") return value ? "true" : "false";
    return fallback;
  }

  function escapeHTML(value) {
    return text(value, "").replace(/[&<>"']/g, function (char) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[char];
    });
  }

  function toCount(value) {
    if (isFiniteNumber(value)) return Math.trunc(value);
    if (typeof value === "string" && value.trim() !== "") {
      var parsed = Number(value);
      return Number.isFinite(parsed) ? Math.trunc(parsed) : null;
    }
    return null;
  }

  function duration(seconds) {
    var span = Math.abs(seconds);
    if (span < 60) return Math.round(span) + "s";
    if (span < 3600) return Math.round(span / 60) + "m";
    if (span < 86400) return Math.round(span / 3600) + "h";
    return Math.round(span / 86400) + "d";
  }

  function ago(now, then) {
    if (!isFiniteNumber(then)) return "unknown";
    var delta = now - then;
    if (!isFiniteNumber(delta)) return "unknown";
    return duration(delta) + (delta >= 0 ? " ago" : " from now");
  }

  function countPills(counts) {
    var source = isObject(counts) ? counts : {};
    var known = STATUS_ORDER.filter(function (status) {
      return Object.prototype.hasOwnProperty.call(source, status);
    });
    var rest = Object.keys(source).filter(function (status) {
      return STATUS_ORDER.indexOf(status) < 0;
    }).sort();
    return known.concat(rest).map(function (status) {
      var count = toCount(source[status]);
      if (count === null) return "";
      return '<span class="pill" data-count="' + escapeHTML(status) + '">' +
        escapeHTML(status) + " " + count + "</span>";
    }).join("");
  }

  function lastActivity(task) {
    return isObject(task) && isFiniteNumber(task.last_activity) ? task.last_activity : -Infinity;
  }

  function newestFirst(tasks) {
    return tasks.slice().sort(function (a, b) {
      var left = lastActivity(a);
      var right = lastActivity(b);
      return left === right ? 0 : right > left ? 1 : -1;
    });
  }

  function taskTable(tasks, now) {
    var rows = tasks.map(function (task) {
      var entry = isObject(task) ? task : {};
      var id = text(entry.id, "unknown");
      var status = text(entry.status, "unknown");
      return '<tr data-task="' + escapeHTML(id) + '" data-status="' + escapeHTML(status) + '">' +
        '<td class="mono">' + escapeHTML(id) + "</td>" +
        "<td>" + escapeHTML(status) + "</td>" +
        '<td class="mono">' + escapeHTML(text(entry.revisions, "unknown")) + "</td>" +
        "<td>" + escapeHTML(text(entry.summary, "no summary")) + "</td>" +
        '<td class="muted">' + escapeHTML(ago(now, entry.last_activity)) + "</td>" +
        "</tr>";
    }).join("");
    return '<div class="table-wrap"><table>' +
      "<thead><tr><th>Task</th><th>Status</th><th>Rev</th><th>Summary</th><th>Last activity</th></tr></thead>" +
      "<tbody>" + rows + "</tbody></table></div>";
  }

  function liveBlocks(live, now) {
    return live.map(function (entry) {
      var item = isObject(entry) ? entry : {};
      var taskId = text(item.task_id, "unknown");
      var kind = text(item.kind, "unknown");
      var provider = text(item.provider, "unknown");
      var lines = Array.isArray(item.lines) ? item.lines : [];
      var body = lines.map(function (line) {
        return escapeHTML(line);
      }).join("\n");
      return '<h4 class="muted mono">' + escapeHTML(
        provider + " \u00b7 " + kind + " \u00b7 " + taskId + " \u00b7 " + ago(now, item.mtime)
      ) + "</h4>" +
        '<pre class="agent-log" data-task="' + escapeHTML(taskId) +
        '" data-kind="' + escapeHTML(kind) + '">' + body + "</pre>";
    }).join("");
  }

  // view.open and view.all hold what the reader toggled, keyed by host and fleet.
  function viewFlag(view, group, key, fallback) {
    var flags = isObject(view) && isObject(view[group]) ? view[group] : {};
    return typeof flags[key] === "boolean" ? flags[key] : fallback;
  }

  function taskSection(tasks, total, key, now, view) {
    var all = viewFlag(view, "all", key, false);
    var sorted = newestFirst(tasks);
    var html = taskTable(all ? sorted : sorted.slice(0, RECENT_TASKS), now);
    if (tasks.length <= RECENT_TASKS) return html;
    var known = Math.max(tasks.length, toCount(total) || 0);
    var shown = all ? tasks.length : RECENT_TASKS;
    return html + '<div class="agent-fleet-more"><span class="muted">Latest ' + shown + " of " + known +
      ' tasks</span><button type="button" data-fleet-all="' + escapeHTML(key) + '" aria-expanded="' + all + '">' +
      (all ? "Show fewer" : known > tasks.length ? "Show latest " + tasks.length : "Show all") + "</button></div>";
  }

  function renderFleet(fleet, now, host, view) {
    var entry = isObject(fleet) ? fleet : {};
    var name = text(entry.name, "unnamed");
    var available = entry.available !== false;
    var tasks = Array.isArray(entry.tasks) ? entry.tasks : [];
    var live = Array.isArray(entry.live) ? entry.live : [];

    var key = host + "/" + name;
    var open = viewFlag(view, "open", key, true);

    var html = '<section class="agent-fleet" data-fleet="' + escapeHTML(name) + '">' +
      '<details class="card"' + (open ? " open" : "") + ">" +
      '<summary class="card-head" data-fleet-open="' + escapeHTML(key) + '"><h3>' + escapeHTML(name) + "</h3>" +
      '<div class="actions">' + countPills(entry.counts) + "</div></summary>";

    if (!available) {
      html += '<p class="muted">Unavailable: ' +
        escapeHTML(text(entry.error, "no error reported")) + "</p>";
    }

    if (tasks.length > 0) {
      html += taskSection(tasks, entry.total_tasks, key, now, view);
    } else if (available) {
      html += '<p class="muted">No tasks</p>';
    }

    html += liveBlocks(live, now);
    html += "</details></section>";
    return html;
  }

  function emptyBlock() {
    return '<div class="card"><p class="muted">No agent fleet data</p></div>';
  }

  function render(snapshot, now, view) {
    var current = isFiniteNumber(now) ? now : Date.now() / 1000;
    try {
      if (!isObject(snapshot) || !Array.isArray(snapshot.fleets)) return emptyBlock();
      var generatedAt = snapshot.generated_at;
      var rawHost = typeof snapshot.hostname === "string" ? snapshot.hostname.trim() : "";
      var host = escapeHTML(rawHost || "unknown host");
      var html = '<h3 class="agent-host" data-host="' + host + '">' + host + "</h3>";
      if (isFiniteNumber(generatedAt) && current - generatedAt > STALE_AFTER) {
        html += '<p class="muted">Stale: snapshot is ' + duration(current - generatedAt) + " old.</p>";
      }
      html += snapshot.fleets.map(function (fleet) {
        return renderFleet(fleet, current, rawHost, view);
      }).join("");
      return html;
    } catch (error) {
      return emptyBlock();
    }
  }

  function mount(options) {
    var opts = isObject(options) ? options : {};
    var panel = opts.panel;
    var list = opts.list;
    var status = opts.status;
    var getToken = opts.getToken;
    var fetchFn = opts.fetch;
    var setIntervalFn = opts.setInterval;
    var clearIntervalFn = opts.clearInterval;
    var intervalMs = isFiniteNumber(opts.intervalMs) && opts.intervalMs > 0 ? opts.intervalMs : 5000;

    var stopped = false;
    var forbidden = false;
    var pending = false;
    var controller = null;
    var timer = null;
    var timerActive = false;

    function setStatus(message) {
      if (status.textContent !== message) status.textContent = message;
    }

    function clearTimer() {
      if (!timerActive) return;
      timerActive = false;
      var id = timer;
      timer = null;
      clearIntervalFn(id);
    }

    var onSnapshot = typeof options.onSnapshot === "function" ? options.onSnapshot : null;

    var hostName = typeof opts.hostName === "function" ? opts.hostName : null;
    function named(snapshot) {
      if (!hostName || !isObject(snapshot)) return snapshot;
      return Object.assign({}, snapshot, { hostname: hostName(snapshot.hostname) });
    }

    // The list is redrawn on every poll, so toggles live here, not in the DOM.
    var view = { open: {}, all: {} };
    var latest = null;

    function focusedControl() {
      var active = typeof document !== "undefined" ? document.activeElement : null;
      if (!active || !active.dataset || typeof list.contains !== "function" || !list.contains(active)) return null;
      if (active.dataset.fleetOpen !== undefined) return { name: "fleetOpen", key: active.dataset.fleetOpen };
      if (active.dataset.fleetAll !== undefined) return { name: "fleetAll", key: active.dataset.fleetAll };
      return null;
    }

    function draw() {
      if (!latest) return;
      var focused = focusedControl();
      list.innerHTML = latest.snapshots.filter(function (snapshot) {
        // A machine that sends no fleets has nothing to list.
        return !(isObject(snapshot) && Array.isArray(snapshot.fleets) && snapshot.fleets.length === 0);
      }).map(function (snapshot) {
        return render(named(snapshot), latest.now, view);
      }).join("");
      if (!focused) return;
      var controls = list.querySelectorAll("[data-fleet-open], [data-fleet-all]");
      for (var i = 0; i < controls.length; i++) {
        if (controls[i].dataset[focused.name] === focused.key) {
          controls[i].focus({ preventScroll: true });
          return;
        }
      }
    }

    function onClick(event) {
      var control = event.target && event.target.closest
        ? event.target.closest("[data-fleet-open], [data-fleet-all]") : null;
      if (!control) return;
      if (control.dataset.fleetAll !== undefined) {
        view.all[control.dataset.fleetAll] = control.getAttribute("aria-expanded") !== "true";
        draw();
      } else {
        // The browser flips <details> itself after this handler.
        view.open[control.dataset.fleetOpen] = !control.parentElement.open;
      }
    }
    // Also covers sections the browser opens itself, such as find-in-page.
    function onToggle(event) {
      var control = event.target && event.target.querySelector
        ? event.target.querySelector("[data-fleet-open]") : null;
      if (control) view.open[control.dataset.fleetOpen] = event.target.open;
    }
    if (typeof list.addEventListener === "function") {
      list.addEventListener("click", onClick);
      list.addEventListener("toggle", onToggle, true);
    }

    function notifySnapshot(payload) {
      if (!onSnapshot) return;
      try {
        onSnapshot(payload);
      } catch (error) {
        // Never break polling when a secondary panel listener throws.
      }
    }

    function showUnavailable() {
      list.innerHTML = "";
      setStatus("Agent fleets are unavailable.");
      notifySnapshot(null);
    }

    async function poll() {
      if (stopped || forbidden || pending) return;
      pending = true;
      var currentController = new AbortController();
      var signal = currentController.signal;
      controller = currentController;
      try {
        var token = await getToken();
        if (stopped || signal.aborted) return;
        if (typeof token !== "string" || !token.trim()) {
          showUnavailable();
          return;
        }
        var response = await fetchFn("/api/agents", {
          cache: "no-store",
          signal: signal,
          headers: { authorization: "Bearer " + token }
        });
        if (stopped || signal.aborted) return;
        if (response.status === 403) {
          forbidden = true;
          clearTimer();
          list.innerHTML = "";
          setStatus("You are not allowed to view agent fleets.");
          notifySnapshot(null);
          return;
        }
        if (!response.ok) {
          showUnavailable();
          return;
        }
        var data = await response.json();
        if (stopped || signal.aborted) return;
        if (!isObject(data) || !Array.isArray(data.snapshots)) {
          showUnavailable();
          return;
        }
        if (data.snapshots.length === 0) {
          list.innerHTML = "";
          setStatus("No agent fleets reporting.");
          notifySnapshot(data);
        } else {
          latest = data;
          draw();
          setStatus("");
          notifySnapshot(data);
        }
      } catch (error) {
        if (stopped || signal.aborted) return;
        showUnavailable();
      } finally {
        if (controller === currentController) {
          controller = null;
        }
        pending = false;
      }
    }

    panel.hidden = false;
    timer = setIntervalFn(poll, intervalMs);
    timerActive = true;
    poll();

    return {
      stop: function () {
        stopped = true;
        clearTimer();
        latest = null;
        if (typeof list.removeEventListener === "function") {
          list.removeEventListener("click", onClick);
          list.removeEventListener("toggle", onToggle, true);
        }
        if (controller) {
          controller.abort();
          controller = null;
        }
        panel.hidden = true;
        list.innerHTML = "";
        setStatus("");
        notifySnapshot(null);
      }
    };
  }

  globalThis.AgentFleets = { render: render, mount: mount };
  if (typeof globalThis.onAgentFleetsReady === "function") {
    try {
      globalThis.onAgentFleetsReady();
    } catch (error) {
      // Ignore hook errors so AgentFleets remains loaded.
    }
  }
})();
