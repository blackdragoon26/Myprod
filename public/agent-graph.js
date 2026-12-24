/* Pure live topology renderer for agent fleets and compute nodes.
 *
 * Loads without touching the DOM. Exposes:
 *   globalThis.AgentGraph.providerBrand(provider) -> "anthropic" | "mistral" | "gemini" | "unknown"
 *   globalThis.AgentGraph.providerIcon(brand) -> inline <svg data-provider-icon="...">
 *   globalThis.AgentGraph.render(agentsSnapshot, nodesSnapshot, now) -> HTML/SVG string
 *
 * Every interpolated string is escaped so hostile runner, provider, or task
 * strings stay inert. Malformed snapshots degrade cleanly to a short empty state.
 */
(function () {
  "use strict";

  var QUEUE_STATUSES = [
    "queued",
    "running",
    "review_pending",
    "reviewing",
    "ready",
    "escalated"
  ];
  var STATUS_LABELS = {
    queued: "queued",
    running: "running",
    review_pending: "pending",
    reviewing: "reviewing",
    ready: "ready",
    escalated: "escalated"
  };
  var STALE_AFTER = 30;
  var MAX_READY_EDGES = 4;

  var SVG_W = 960;
  var PAD_X = 24;
  var PAD_Y = 36;
  var MACHINE_W = 280;
  var QUEUE_W = 216;
  var QUEUE_H = 180;
  var MACHINE_GAP = 26;
  var AGENT_H = 44;
  var AGENT_GAP = 8;
  var AGENT_PAD_X = 12;

  var FONT_SANS = "Inter, ui-sans-serif, system-ui, -apple-system, sans-serif";
  var FONT_MONO = "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace";

  function isObject(value) {
    return typeof value === "object" && value !== null && !Array.isArray(value);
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

  function num(value) {
    if (!isFiniteNumber(value)) return "0";
    return String(Math.round(value * 10) / 10);
  }

  function clamp(value, min, max) {
    if (!isFiniteNumber(value)) return min;
    if (value < min) return min;
    if (value > max) return max;
    return value;
  }

  function clip(value, maxLen) {
    var str = text(value, "");
    if (str.length <= maxLen) return str;
    return str.slice(0, Math.max(1, maxLen - 1)) + "\u2026";
  }

  function duration(seconds) {
    var span = Math.abs(seconds);
    if (span < 60) return Math.round(span) + "s";
    if (span < 3600) return Math.round(span / 60) + "m";
    if (span < 86400) return Math.round(span / 3600) + "h";
    return Math.round(span / 86400) + "d";
  }

  function normalizeRole(kind) {
    if (typeof kind !== "string") return "idle";
    var k = kind.trim().toLowerCase();
    if (k === "review" || k === "reviewer" || k === "reviewing") return "review";
    if (k === "boss") return "boss";
    if (k === "worker" || k === "writer" || k === "running" || k === "work") return "worker";
    return "idle";
  }

  function providerBrand(provider) {
    if (typeof provider !== "string") return "unknown";
    var key = provider.trim().toLowerCase();
    if (!key) return "unknown";
    if (
      key === "claude" || key === "anthropic" ||
      key.indexOf("claude-") === 0 || key.indexOf("claude_") === 0 ||
      key.indexOf("anthropic-") === 0 || key.indexOf("anthropic/") === 0
    ) {
      return "anthropic";
    }
    if (
      key === "vibe" || key === "mistral" ||
      key.indexOf("vibe-") === 0 || key.indexOf("vibe_") === 0 ||
      key.indexOf("mistral-") === 0 || key.indexOf("mistral/") === 0
    ) {
      return "mistral";
    }
    if (
      key === "antigravity" || key === "agy" || key === "gemini" ||
      key.indexOf("antigravity-") === 0 || key.indexOf("agy-") === 0 ||
      key.indexOf("gemini-") === 0 || key.indexOf("gemini/") === 0
    ) {
      return "gemini";
    }
    return "unknown";
  }

  function providerIcon(brand) {
    var normalized = providerBrand(brand);
    var open = '<svg data-provider-icon="' + normalized +
      '" x="0" y="0" width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true">';
    if (normalized === "anthropic") {
      return open +
        '<path d="M14.7 4.5h2.9L22 19.5h-3.1l-1-3.1h-4.7l-1 3.1H9.1L14.7 4.5zm.8 4.4-1.5 4.9h3l-1.5-4.9z" fill="#d97757"></path>' +
        '<path d="M6.4 4.5h2.9L4.9 19.5H2L6.4 4.5z" fill="#d97757" opacity="0.82"></path>' +
        "</svg>";
    }
    if (normalized === "mistral") {
      return open +
        '<rect x="3" y="4" width="4" height="3.5" fill="#facc15"></rect>' +
        '<rect x="17" y="4" width="4" height="3.5" fill="#facc15"></rect>' +
        '<rect x="3" y="8" width="7.5" height="3.5" fill="#fb923c"></rect>' +
        '<rect x="13.5" y="8" width="7.5" height="3.5" fill="#fb923c"></rect>' +
        '<rect x="3" y="12" width="18" height="3.5" fill="#f97316"></rect>' +
        '<rect x="3" y="16" width="4" height="4" fill="#ea580c"></rect>' +
        '<rect x="10" y="16" width="4" height="4" fill="#ea580c"></rect>' +
        '<rect x="17" y="16" width="4" height="4" fill="#ea580c"></rect>' +
        "</svg>";
    }
    if (normalized === "gemini") {
      return open +
        '<path d="M12 2.5C12.9 7.8 16.2 11.1 21.5 12C16.2 12.9 12.9 16.2 12 21.5C11.1 16.2 7.8 12.9 2.5 12C7.8 11.1 11.1 7.8 12 2.5Z" fill="#4285f4"></path>' +
        "</svg>";
    }
    return open +
      '<circle cx="12" cy="12" r="7.5" stroke="#6b7280" stroke-width="2"></circle>' +
      '<circle cx="12" cy="12" r="2.5" fill="#6b7280"></circle>' +
      "</svg>";
  }

  function brandAccent(brand) {
    if (brand === "anthropic") return "#d97757";
    if (brand === "mistral") return "#f97316";
    if (brand === "gemini") return "#4285f4";
    return "#6b7280";
  }

  function isCrossModel(writerProvider, reviewerProvider) {
    var wb = providerBrand(writerProvider);
    var rb = providerBrand(reviewerProvider);
    if (wb !== "unknown" || rb !== "unknown") {
      return wb !== rb;
    }
    var wp = typeof writerProvider === "string" ? writerProvider.trim().toLowerCase() : "";
    var rp = typeof reviewerProvider === "string" ? reviewerProvider.trim().toLowerCase() : "";
    return wp !== "" && rp !== "" && wp !== rp;
  }

  function indexNodes(nodesSnapshot) {
    var map = Object.create(null);
    var list = null;
    if (Array.isArray(nodesSnapshot)) {
      list = nodesSnapshot;
    } else if (isObject(nodesSnapshot) && Array.isArray(nodesSnapshot.nodes)) {
      list = nodesSnapshot.nodes;
    }
    if (!list) return map;

    for (var i = 0; i < list.length; i++) {
      var item = list[i];
      if (!isObject(item)) continue;
      var host = typeof item.hostname === "string" ? item.hostname.trim() : "";
      if (!host) continue;

      map[host.toLowerCase()] = {
        hostname: host,
        arch: typeof item.arch === "string" ? item.arch.trim() : "",
        stale: item.stale === true
      };
    }
    return map;
  }

  function aggregateCounts(fleets) {
    var totals = Object.create(null);
    for (var i = 0; i < QUEUE_STATUSES.length; i++) {
      totals[QUEUE_STATUSES[i]] = 0;
    }
    for (var f = 0; f < fleets.length; f++) {
      var fleet = fleets[f];
      if (!isObject(fleet) || !isObject(fleet.counts)) continue;
      for (var s = 0; s < QUEUE_STATUSES.length; s++) {
        var key = QUEUE_STATUSES[s];
        var val = toCount(fleet.counts[key]);
        if (val !== null && val > 0) {
          totals[key] += val;
        }
      }
    }
    return totals;
  }

  // One short word per agent: the job it is doing, or whether it could take one.
  function agentBadge(machine, agent, benched) {
    if (agent.role === "review") return "critic";
    if (agent.role !== "idle") return agent.role;
    if (machine.online === false) return "offline";
    if (benched[agent.provider]) return "resting";
    return machine.paused ? "paused" : "ready";
  }

  function benchedProviders(fleets) {
    var benched = Object.create(null);
    fleets.forEach(function (fleet) {
      (Array.isArray(fleet.benches) ? fleet.benches : []).forEach(function (bench) {
        if (isObject(bench) && typeof bench.provider === "string") benched[bench.provider.trim()] = true;
      });
    });
    return benched;
  }

  function providerLabel(ai, provider) {
    var catalog = isObject(ai) && isObject(ai.catalog) ? ai.catalog : {};
    var entry = Object.prototype.hasOwnProperty.call(catalog, provider) ? catalog[provider] : null;
    return isObject(entry) && typeof entry.label === "string" && entry.label.trim() ? entry.label.trim() : provider;
  }

  function collectMachines(fleets, nodeMap, ai) {
    var byName = Object.create(null);
    var order = [];

    function ensureMachine(rawRunner, opts) {
      if (typeof rawRunner !== "string") return null;
      var runner = rawRunner.trim();
      if (!runner) return null;
      var machine = byName[runner];
      if (!machine) {
        var matchedNode = nodeMap[runner.toLowerCase()] || null;
        var initialOnline = opts && typeof opts.online === "boolean" ? opts.online : true;
        machine = {
          runner: runner,
          arch: matchedNode && matchedNode.arch ? matchedNode.arch : "",
          online: initialOnline,
          onlineExplicit: Boolean(opts && opts.explicit && typeof opts.online === "boolean"),
          node: matchedNode,
          agentsByProvider: Object.create(null),
          agentOrder: []
        };
        byName[runner] = machine;
        order.push(machine);
      }
      if (opts) {
        if (typeof opts.arch === "string" && opts.arch.trim() && !machine.arch) {
          machine.arch = opts.arch.trim();
        }
        if (typeof opts.online === "boolean") {
          if (opts.explicit) {
            machine.online = opts.online;
            machine.onlineExplicit = true;
          } else if (!machine.onlineExplicit && opts.online) {
            machine.online = true;
          }
        }
      }
      return machine;
    }

    function ensureAgent(machine, rawProvider) {
      if (!machine || typeof rawProvider !== "string") return null;
      var provider = rawProvider.trim();
      if (!provider) return null;
      var agent = machine.agentsByProvider[provider];
      if (!agent) {
        agent = {
          provider: provider,
          brand: providerBrand(provider),
          role: "idle",
          model: "",
          task_id: null
        };
        machine.agentsByProvider[provider] = agent;
        machine.agentOrder.push(agent);
      }
      return agent;
    }

    // Pass 1: Explicit runner declarations.
    for (var f1 = 0; f1 < fleets.length; f1++) {
      var fleet1 = fleets[f1];
      if (!isObject(fleet1) || !Array.isArray(fleet1.runners)) continue;
      for (var r = 0; r < fleet1.runners.length; r++) {
        var entry = fleet1.runners[r];
        if (!isObject(entry)) continue;
        var hasOnline = typeof entry.online === "boolean";
        var machine = ensureMachine(entry.runner, {
          arch: entry.arch,
          online: hasOnline ? entry.online : true,
          explicit: hasOnline
        });
        if (!machine) continue;

        if (Array.isArray(entry.providers)) {
          for (var p = 0; p < entry.providers.length; p++) {
            ensureAgent(machine, entry.providers[p]);
          }
        }
        if (typeof entry.provider === "string" && entry.provider.trim()) {
          ensureAgent(machine, entry.provider);
        }

        if (entry.paused === true) machine.paused = true;
        // A runner can hold several attempts; mark every AI that is working.
        (Array.isArray(entry.active_attempts) ? entry.active_attempts : []).forEach(function (attempt) {
          if (!isObject(attempt) || machine.online === false) return;
          var busy = ensureAgent(machine, attempt.provider);
          if (!busy || busy.task_id) return;
          busy.role = normalizeRole(attempt.kind) === "idle" ? "worker" : normalizeRole(attempt.kind);
          busy.task_id = typeof attempt.task_id === "string" ? attempt.task_id.trim() : null;
          busy.model = typeof attempt.model === "string" ? attempt.model.trim() : "";
        });

        var runnerTask = typeof entry.task_id === "string" ? entry.task_id.trim() : "";
        if (runnerTask && machine.online !== false) {
          var activeProvider = typeof entry.provider === "string" && entry.provider.trim()
            ? entry.provider.trim()
            : (machine.agentOrder.length === 1 ? machine.agentOrder[0].provider : "");
          if (activeProvider) {
            var activeAgent = ensureAgent(machine, activeProvider);
            if (activeAgent) {
              var runnerRole = normalizeRole(entry.kind);
              activeAgent.role = runnerRole === "idle" ? "worker" : runnerRole;
              activeAgent.task_id = runnerTask;
            }
          }
        }
      }
    }

    // The chat runs beside the queue, on a machine of its own choosing.
    var chat = isObject(ai) && isObject(ai.chat) ? ai.chat : null;
    var chatMachine = chat ? ensureMachine(chat.runner, { online: true, explicit: false }) : null;
    if (chatMachine) {
      (Array.isArray(chat.providers) ? chat.providers : []).forEach(function (provider) {
        ensureAgent(chatMachine, provider);
      });
      (Array.isArray(chat.active) ? chat.active : []).forEach(function (turn) {
        var talking = isObject(turn) && chatMachine.online !== false ? ensureAgent(chatMachine, turn.provider) : null;
        if (!talking || talking.role !== "idle") return;
        talking.role = "boss";
        talking.model = typeof turn.model === "string" ? turn.model.trim() : "";
      });
    }

    // Pass 2: Active live streams (infer runners/agents and active state).
    for (var f2 = 0; f2 < fleets.length; f2++) {
      var fleet2 = fleets[f2];
      if (!isObject(fleet2) || !Array.isArray(fleet2.live)) continue;
      for (var l = 0; l < fleet2.live.length; l++) {
        var liveItem = fleet2.live[l];
        if (!isObject(liveItem)) continue;
        var liveMachine = ensureMachine(liveItem.runner, { online: true, explicit: false });
        if (!liveMachine) continue;
        var liveAgent = ensureAgent(liveMachine, liveItem.provider);
        var liveTask = typeof liveItem.task_id === "string" ? liveItem.task_id.trim() : "";
        if (liveAgent && liveTask && liveMachine.online !== false && !liveAgent.task_id) {
          var liveRole = normalizeRole(liveItem.kind);
          liveAgent.role = liveRole === "idle" ? "worker" : liveRole;
          liveAgent.task_id = liveTask;
        }
      }
    }

    // Pass 3: Tasks (infer any missing machines/providers; only assign active
    // role/task_id when the task is actively running or reviewing).
    for (var f3 = 0; f3 < fleets.length; f3++) {
      var fleet3 = fleets[f3];
      if (!isObject(fleet3) || !Array.isArray(fleet3.tasks)) continue;
      for (var t = 0; t < fleet3.tasks.length; t++) {
        var task = fleet3.tasks[t];
        if (!isObject(task)) continue;
        var taskId = typeof task.id === "string" ? task.id.trim() : "";
        var status = typeof task.status === "string" ? task.status.trim().toLowerCase() : "";

        if (typeof task.worker_runner === "string" && task.worker_runner.trim()) {
          var wm = ensureMachine(task.worker_runner, {
            online: status === "running",
            explicit: false
          });
          var wag = ensureAgent(wm, task.worker_provider);
          if (wm && wag && status === "running" && taskId && wm.online !== false && !wag.task_id) {
            wag.role = "worker";
            wag.task_id = taskId;
          }
        }

        if (typeof task.reviewer_runner === "string" && task.reviewer_runner.trim()) {
          var rm = ensureMachine(task.reviewer_runner, {
            online: status === "reviewing",
            explicit: false
          });
          var rag = ensureAgent(rm, task.reviewer_provider);
          if (rm && rag && status === "reviewing" && taskId && rm.online !== false && !rag.task_id) {
            rag.role = "review";
            rag.task_id = taskId;
          }
        }
      }
    }

    return order;
  }

  // People read names, not ids. Older tasks have none, so say whose task it is.
  function taskName(task) {
    var short = typeof task.short_name === "string" ? task.short_name.trim() : "";
    if (short) return short;
    var project = typeof task.project === "string" ? task.project.trim() : "";
    return project ? project + " task" : "";
  }

  function taskNames(fleets) {
    var names = Object.create(null);
    fleets.forEach(function (fleet) {
      (Array.isArray(fleet.tasks) ? fleet.tasks : []).forEach(function (task) {
        if (isObject(task) && typeof task.id === "string") names[task.id.trim()] = taskName(task);
      });
    });
    return names;
  }

  function agentKey(runner, provider) {
    return runner + ":" + provider;
  }

  function collectEdges(fleets, agentPos) {
    var edges = [];
    var seen = Object.create(null);
    var readyCandidates = [];

    function pushEdge(edge) {
      var dedup = edge.kind + "|" + edge.taskId + "|" + edge.from + "|" + edge.to;
      if (seen[dedup]) return;
      seen[dedup] = true;
      edges.push(edge);
    }

    for (var f = 0; f < fleets.length; f++) {
      var fleet = fleets[f];
      if (!isObject(fleet) || !Array.isArray(fleet.tasks)) continue;
      for (var t = 0; t < fleet.tasks.length; t++) {
        var task = fleet.tasks[t];
        if (!isObject(task)) continue;
        var taskId = typeof task.id === "string" ? task.id.trim() : "";
        var status = typeof task.status === "string" ? task.status.trim().toLowerCase() : "";
        var wRunner = typeof task.worker_runner === "string" ? task.worker_runner.trim() : "";
        var wProv = typeof task.worker_provider === "string" ? task.worker_provider.trim() : "";
        var rRunner = typeof task.reviewer_runner === "string" ? task.reviewer_runner.trim() : "";
        var rProv = typeof task.reviewer_provider === "string" ? task.reviewer_provider.trim() : "";

        var wKey = wRunner && wProv ? agentKey(wRunner, wProv) : "";
        var rKey = rRunner && rProv ? agentKey(rRunner, rProv) : "";
        var hasW = wKey && Boolean(agentPos[wKey]);
        var hasR = rKey && Boolean(agentPos[rKey]);

        if (status === "running" && hasW) {
          pushEdge({
            kind: "writer-to-queue",
            taskId: taskId || "running",
            status: "running",
            from: wKey,
            to: "queue",
            crossModel: false,
            active: true
          });
        } else if (status === "reviewing") {
          if (hasW && hasR) {
            pushEdge({
              kind: "writer-to-reviewer",
              taskId: taskId || "reviewing",
              status: "reviewing",
              from: wKey,
              to: rKey,
              crossModel: isCrossModel(wProv, rProv),
              active: true
            });
          } else if (hasR) {
            pushEdge({
              kind: "queue-to-reviewer",
              taskId: taskId || "reviewing",
              status: "reviewing",
              from: "queue",
              to: rKey,
              crossModel: false,
              active: true
            });
          }
        } else if (status === "ready" && hasW && hasR) {
          readyCandidates.push({
            taskId: taskId || "ready",
            from: wKey,
            to: rKey,
            crossModel: isCrossModel(wProv, rProv),
            activity: isFiniteNumber(task.last_activity) ? task.last_activity : -1,
            order: readyCandidates.length
          });
        }
      }
    }

    readyCandidates.sort(function (a, b) {
      if (b.activity !== a.activity) return b.activity - a.activity;
      return a.order - b.order;
    });

    var limit = Math.min(MAX_READY_EDGES, readyCandidates.length);
    for (var i = 0; i < limit; i++) {
      var rc = readyCandidates[i];
      pushEdge({
        kind: "writer-to-reviewer",
        taskId: rc.taskId,
        status: "ready",
        from: rc.from,
        to: rc.to,
        crossModel: rc.crossModel,
        active: false
      });
    }

    return edges;
  }

  function computeLayout(machines) {
    var leftMachines = [];
    var rightMachines = [];

    if (machines.length === 1) {
      leftMachines.push(machines[0]);
    } else {
      for (var i = 0; i < machines.length; i++) {
        if (i % 2 === 0) leftMachines.push(machines[i]);
        else rightMachines.push(machines[i]);
      }
    }

    var leftX = machines.length === 1 ? 116 : PAD_X;
    var queueX = machines.length === 1 ? 560 : Math.round((SVG_W - QUEUE_W) / 2);
    var rightX = SVG_W - PAD_X - MACHINE_W;

    var machineRects = [];
    var agentPos = Object.create(null);

    function layoutColumn(list, colX, colName) {
      var y = PAD_Y;
      for (var idx = 0; idx < list.length; idx++) {
        var machine = list[idx];
        var metricsLine = machine.node && machine.node.stale ? "stale" : "";
        var headerH = metricsLine ? 62 : 44;
        var count = machine.agentOrder.length;
        var bodyH = count > 0
          ? count * AGENT_H + (count - 1) * AGENT_GAP + 14
          : 38;
        var h = headerH + bodyH;
        var mRect = {
          x: colX,
          y: y,
          w: MACHINE_W,
          h: h,
          headerH: headerH,
          metricsLine: metricsLine,
          col: colName,
          machine: machine
        };
        machineRects.push(mRect);

        var ay = y + headerH + 4;
        for (var a = 0; a < count; a++) {
          var ag = machine.agentOrder[a];
          agentPos[agentKey(machine.runner, ag.provider)] = {
            x: colX + AGENT_PAD_X,
            y: ay,
            w: MACHINE_W - AGENT_PAD_X * 2,
            h: AGENT_H,
            col: colName,
            runner: machine.runner,
            agent: ag
          };
          ay += AGENT_H + AGENT_GAP;
        }
        y += h + MACHINE_GAP;
      }
      return list.length > 0 ? (y - MACHINE_GAP - PAD_Y) : 0;
    }

    var leftH = layoutColumn(leftMachines, leftX, "left");
    var rightH = layoutColumn(rightMachines, rightX, "right");
    var contentH = Math.max(leftH, rightH, QUEUE_H);

    var qPos = {
      x: queueX,
      y: PAD_Y + Math.round((contentH - QUEUE_H) / 2),
      w: QUEUE_W,
      h: QUEUE_H
    };

    return {
      machineRects: machineRects,
      agentPos: agentPos,
      qPos: qPos,
      baseH: PAD_Y * 2 + contentH
    };
  }

  function segmentIntersectsQueue(sx, sy, tx, ty, qPos) {
    var minX = Math.min(sx, tx);
    var maxX = Math.max(sx, tx);
    if (maxX <= qPos.x - 8 || minX >= qPos.x + qPos.w + 8) return false;
    var spanX = tx - sx;
    if (Math.abs(spanX) < 1) return false;
    var t1 = clamp((qPos.x - 8 - sx) / spanX, 0, 1);
    var t2 = clamp((qPos.x + qPos.w + 8 - sx) / spanX, 0, 1);
    var y1 = sy + (ty - sy) * t1;
    var y2 = sy + (ty - sy) * t2;
    var segMinY = Math.min(y1, y2);
    var segMaxY = Math.max(y1, y2);
    return segMaxY >= qPos.y - 16 && segMinY <= qPos.y + qPos.h + 16;
  }

  function routeEdges(edges, agentPos, qPos) {
    var routed = [];
    var lanes = {
      queueLeft: 0,
      queueRight: 0,
      aboveQueue: 0,
      belowQueue: 0,
      directCross: 0,
      sameColLeft: 0,
      sameColRight: 0,
      selfLoop: 0
    };

    for (var i = 0; i < edges.length; i++) {
      var edge = edges[i];
      var sx, sy, cx1, cy1, cx2, cy2, tx, ty;
      var qCx = qPos.x + qPos.w / 2;
      var qCy = qPos.y + qPos.h / 2;

      if (edge.kind === "writer-to-queue") {
        var w = agentPos[edge.from];
        if (!w) continue;
        var wCx = w.x + w.w / 2;
        sy = w.y + w.h / 2;
        if (wCx < qCx) {
          var qlIdx = lanes.queueLeft++;
          sx = w.x + w.w;
          tx = qPos.x;
          ty = clamp(sy + (qlIdx % 2 === 0 ? -1 : 1) * Math.ceil(qlIdx / 2) * 18, qPos.y + 28, qPos.y + qPos.h - 28);
          var dxL = Math.max(24, (tx - sx) * 0.48);
          cx1 = sx + dxL;
          cy1 = sy;
          cx2 = tx - dxL;
          cy2 = ty;
        } else {
          var qrIdx = lanes.queueRight++;
          sx = w.x;
          tx = qPos.x + qPos.w;
          ty = clamp(sy + (qrIdx % 2 === 0 ? -1 : 1) * Math.ceil(qrIdx / 2) * 18, qPos.y + 28, qPos.y + qPos.h - 28);
          var dxR = Math.max(24, (sx - tx) * 0.48);
          cx1 = sx - dxR;
          cy1 = sy;
          cx2 = tx + dxR;
          cy2 = ty;
        }
      } else if (edge.kind === "queue-to-reviewer") {
        var rOnly = agentPos[edge.to];
        if (!rOnly) continue;
        var rOnlyCx = rOnly.x + rOnly.w / 2;
        ty = rOnly.y + rOnly.h / 2;
        if (rOnlyCx < qCx) {
          var qrlIdx = lanes.queueLeft++;
          sx = qPos.x;
          sy = clamp(ty + (qrlIdx % 2 === 0 ? -1 : 1) * Math.ceil(qrlIdx / 2) * 18, qPos.y + 28, qPos.y + qPos.h - 28);
          tx = rOnly.x + rOnly.w;
          var dxQL = Math.max(24, (sx - tx) * 0.48);
          cx1 = sx - dxQL;
          cy1 = sy;
          cx2 = tx + dxQL;
          cy2 = ty;
        } else {
          var qrrIdx = lanes.queueRight++;
          sx = qPos.x + qPos.w;
          sy = clamp(ty + (qrrIdx % 2 === 0 ? -1 : 1) * Math.ceil(qrrIdx / 2) * 18, qPos.y + 28, qPos.y + qPos.h - 28);
          tx = rOnly.x;
          var dxQR = Math.max(24, (tx - sx) * 0.48);
          cx1 = sx + dxQR;
          cy1 = sy;
          cx2 = tx - dxQR;
          cy2 = ty;
        }
      } else {
        // writer-to-reviewer
        var wPos = agentPos[edge.from];
        var rPos = agentPos[edge.to];
        if (!wPos || !rPos) continue;

        if (edge.from === edge.to) {
          // Self-edge on same agent: bow out into the open center gutter.
          var sLane = lanes.selfLoop++;
          var sDir = wPos.col === "left" ? 1 : -1;
          var sEdgeX = sDir > 0 ? (wPos.x + wPos.w) : wPos.x;
          sx = sEdgeX;
          tx = sEdgeX;
          sy = wPos.y + wPos.h * 0.28;
          ty = wPos.y + wPos.h * 0.72;
          var sOut = sEdgeX + sDir * (36 + sLane * 14);
          cx1 = sOut;
          cy1 = sy - 10;
          cx2 = sOut;
          cy2 = ty + 10;
        } else if (wPos.col === rPos.col) {
          // Same column (same machine or sibling machine): bow into the center gutter.
          var cDir = wPos.col === "left" ? 1 : -1;
          var cLane = cDir > 0 ? lanes.sameColLeft++ : lanes.sameColRight++;
          sx = cDir > 0 ? (wPos.x + wPos.w) : wPos.x;
          tx = cDir > 0 ? (rPos.x + rPos.w) : rPos.x;
          sy = wPos.y + wPos.h / 2;
          ty = rPos.y + rPos.h / 2;
          var bow = clamp(Math.abs(ty - sy) * 0.22, 28, 52) + cLane * 14;
          var cOut = (cDir > 0 ? Math.max(sx, tx) : Math.min(sx, tx)) + cDir * bow;
          cx1 = cOut;
          cy1 = sy;
          cx2 = cOut;
          cy2 = ty;
        } else if (wPos.x + wPos.w <= rPos.x) {
          // Writer is LEFT of Reviewer -> exit writer's RIGHT edge, enter reviewer's LEFT edge.
          sx = wPos.x + wPos.w;
          sy = wPos.y + wPos.h / 2;
          tx = rPos.x;
          ty = rPos.y + rPos.h / 2;
          if (segmentIntersectsQueue(sx, sy, tx, ty, qPos)) {
            var goAboveLR = ((sy + ty) / 2) < qCy;
            var laneLR = goAboveLR ? lanes.aboveQueue++ : lanes.belowQueue++;
            var archLR = goAboveLR
              ? (qPos.y - 28 - laneLR * 24)
              : (qPos.y + qPos.h + 28 + laneLR * 24);
            var cyLR = (archLR - 0.125 * (sy + ty)) / 0.75;
            cx1 = sx + (tx - sx) * 0.24;
            cy1 = cyLR;
            cx2 = tx - (tx - sx) * 0.24;
            cy2 = cyLR;
          } else {
            var dLaneLR = lanes.directCross++;
            var bumpLR = (dLaneLR % 2 === 0 ? -1 : 1) * Math.ceil(dLaneLR / 2) * 18;
            var dxLR = (tx - sx) * 0.36;
            cx1 = sx + dxLR;
            cy1 = sy + bumpLR;
            cx2 = tx - dxLR;
            cy2 = ty + bumpLR;
          }
        } else {
          // Writer is RIGHT of Reviewer -> exit writer's LEFT edge, enter reviewer's RIGHT edge.
          sx = wPos.x;
          sy = wPos.y + wPos.h / 2;
          tx = rPos.x + rPos.w;
          ty = rPos.y + rPos.h / 2;
          if (segmentIntersectsQueue(sx, sy, tx, ty, qPos)) {
            var goAboveRL = ((sy + ty) / 2) < qCy;
            var laneRL = goAboveRL ? lanes.aboveQueue++ : lanes.belowQueue++;
            var archRL = goAboveRL
              ? (qPos.y - 28 - laneRL * 24)
              : (qPos.y + qPos.h + 28 + laneRL * 24);
            var cyRL = (archRL - 0.125 * (sy + ty)) / 0.75;
            cx1 = sx - (sx - tx) * 0.24;
            cy1 = cyRL;
            cx2 = tx + (sx - tx) * 0.24;
            cy2 = cyRL;
          } else {
            var dLaneRL = lanes.directCross++;
            var bumpRL = (dLaneRL % 2 === 0 ? -1 : 1) * Math.ceil(dLaneRL / 2) * 18;
            var dxRL = (sx - tx) * 0.36;
            cx1 = sx - dxRL;
            cy1 = sy + bumpRL;
            cx2 = tx + dxRL;
            cy2 = ty + bumpRL;
          }
        }
      }

      var labelX = 0.125 * sx + 0.375 * cx1 + 0.375 * cx2 + 0.125 * tx;
      var labelY = 0.125 * sy + 0.375 * cy1 + 0.375 * cy2 + 0.125 * ty;
      var pathD = "M " + num(sx) + " " + num(sy) +
        " C " + num(cx1) + " " + num(cy1) + ", " +
        num(cx2) + " " + num(cy2) + ", " +
        num(tx) + " " + num(ty);

      routed.push({
        edge: edge,
        pathD: pathD,
        labelX: labelX,
        labelY: labelY,
        minY: Math.min(sy, ty, labelY - 12),
        maxY: Math.max(sy, ty, labelY + 12)
      });
    }

    return routed;
  }

  function renderDefs() {
    return "<defs>" +
      '<marker id="ag-arrow-work" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6.5" markerHeight="6.5" orient="auto">' +
      '<path d="M 1 1.5 L 9 5 L 1 8.5 z" fill="#2563eb"></path>' +
      "</marker>" +
      '<marker id="ag-arrow-review" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6.5" markerHeight="6.5" orient="auto">' +
      '<path d="M 1 1.5 L 9 5 L 1 8.5 z" fill="#1d6a45"></path>' +
      "</marker>" +
      '<marker id="ag-arrow-cross" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="7" markerHeight="7" orient="auto">' +
      '<path d="M 1 1.5 L 9 5 L 1 8.5 z" fill="#7c3aed"></path>' +
      "</marker>" +
      '<marker id="ag-arrow-ready" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6" markerHeight="6" orient="auto">' +
      '<path d="M 1 1.5 L 9 5 L 1 8.5 z" fill="#64748b"></path>' +
      "</marker>" +
      "</defs>";
  }

  function renderQueueNode(qPos, counts) {
    var html = '<g class="agent-graph-queue" data-node="queue">' +
      '<rect x="' + num(qPos.x) + '" y="' + num(qPos.y) +
      '" width="' + num(qPos.w) + '" height="' + num(qPos.h) +
      '" rx="10" fill="var(--surface, #ffffff)" stroke="var(--border-strong, #c6c6c6)" stroke-width="1.5"></rect>' +
      '<rect x="' + num(qPos.x) + '" y="' + num(qPos.y) +
      '" width="' + num(qPos.w) + '" height="34" rx="10" fill="var(--surface-2, #f8f8f8)"></rect>' +
      '<line x1="' + num(qPos.x) + '" y1="' + num(qPos.y + 34) +
      '" x2="' + num(qPos.x + qPos.w) + '" y2="' + num(qPos.y + 34) +
      '" stroke="var(--border, #e0e0e0)" stroke-width="1"></line>' +
      '<text x="' + num(qPos.x + qPos.w / 2) + '" y="' + num(qPos.y + 22) +
      '" text-anchor="middle" font-family="' + escapeHTML(FONT_SANS) +
      '" font-size="12.5" font-weight="600" fill="var(--text, #171717)">Queue Hub</text>';

    var cellW = (qPos.w - 24) / 2;
    var cellH = 38;
    var startX = qPos.x + 8;
    var startY = qPos.y + 44;

    for (var i = 0; i < QUEUE_STATUSES.length; i++) {
      var status = QUEUE_STATUSES[i];
      var count = toCount(counts[status]);
      if (count === null) count = 0;
      var col = i % 2;
      var row = Math.floor(i / 2);
      var cx = startX + col * (cellW + 8);
      var cy = startY + row * (cellH + 6);

      var fill = "var(--surface-2, #f8f8f8)";
      var stroke = "var(--border, #e0e0e0)";
      var numColor = "var(--text, #171717)";
      if (count > 0 && status === "running") {
        fill = "rgba(37, 99, 235, 0.10)";
        stroke = "rgba(37, 99, 235, 0.35)";
        numColor = "#2563eb";
      } else if (count > 0 && status === "reviewing") {
        fill = "rgba(124, 58, 237, 0.10)";
        stroke = "rgba(124, 58, 237, 0.35)";
        numColor = "#7c3aed";
      } else if (count > 0 && status === "escalated") {
        fill = "var(--bad-bg, #fbefef)";
        stroke = "var(--bad-border, #eccdcd)";
        numColor = "var(--bad, #a33b3b)";
      } else if (count > 0 && status === "ready") {
        fill = "var(--ok-bg, #eef6f0)";
        stroke = "var(--ok-border, #cce3d3)";
        numColor = "var(--ok, #1d6a45)";
      }

      html += '<g data-count="' + escapeHTML(status) + '">' +
        '<rect x="' + num(cx) + '" y="' + num(cy) +
        '" width="' + num(cellW) + '" height="' + num(cellH) +
        '" rx="6" fill="' + fill + '" stroke="' + stroke + '" stroke-width="1"></rect>' +
        '<text x="' + num(cx + 8) + '" y="' + num(cy + 15) +
        '" font-family="' + escapeHTML(FONT_SANS) +
        '" font-size="10" fill="var(--text-muted, #535353)">' +
        escapeHTML(STATUS_LABELS[status] || status) + "</text>" +
        '<text x="' + num(cx + cellW - 8) + '" y="' + num(cy + 30) +
        '" text-anchor="end" font-family="' + escapeHTML(FONT_MONO) +
        '" font-size="13" font-weight="600" fill="' + numColor + '">' +
        String(count) + "</text></g>";
    }

    html += "</g>";
    return html;
  }

  function renderMachines(machineRects, agentPos, ai, benched, names) {
    var html = '<g class="agent-graph-machines">';

    for (var i = 0; i < machineRects.length; i++) {
      var rect = machineRects[i];
      var machine = rect.machine;
      var online = machine.online !== false;
      var borderColor = online ? "var(--border-strong, #c6c6c6)" : "var(--border, #e0e0e0)";
      var statusText = online ? "online" : "offline";
      var statusFill = online ? "var(--ok-bg, #eef6f0)" : "var(--bad-bg, #fbefef)";
      var statusStroke = online ? "var(--ok-border, #cce3d3)" : "var(--bad-border, #eccdcd)";
      var statusColor = online ? "var(--ok, #1d6a45)" : "var(--bad, #a33b3b)";

      html += '<g class="agent-graph-machine" data-machine="' + escapeHTML(machine.runner) +
        '" data-online="' + (online ? "true" : "false") + '">' +
        '<rect x="' + num(rect.x) + '" y="' + num(rect.y) +
        '" width="' + num(rect.w) + '" height="' + num(rect.h) +
        '" rx="8" fill="var(--surface, #ffffff)" stroke="' + borderColor +
        '" stroke-width="1.25"' + (online ? "" : ' stroke-dasharray="4 3" opacity="0.86"') + "></rect>";

      // Hostname
      html += '<text x="' + num(rect.x + 12) + '" y="' + num(rect.y + 21) +
        '" font-family="' + escapeHTML(FONT_SANS) +
        '" font-size="13" font-weight="600" fill="var(--text, #171717)">' +
        escapeHTML(clip(machine.runner, 22)) + "</text>";

      // Arch subtitle
      if (machine.arch) {
        html += '<text x="' + num(rect.x + 12) + '" y="' + num(rect.y + 36) +
          '" font-family="' + escapeHTML(FONT_MONO) +
          '" font-size="10.5" fill="var(--text-muted, #535353)">' +
          escapeHTML(clip(machine.arch, 18)) + "</text>";
      }

      // Online / offline status pill
      var pillW = 54;
      var pillX = rect.x + rect.w - 12 - pillW;
      var pillY = rect.y + 10;
      html += '<rect x="' + num(pillX) + '" y="' + num(pillY) +
        '" width="' + num(pillW) + '" height="18" rx="9" fill="' + statusFill +
        '" stroke="' + statusStroke + '" stroke-width="1"></rect>' +
        '<text x="' + num(pillX + pillW / 2) + '" y="' + num(pillY + 12.5) +
        '" text-anchor="middle" font-family="' + escapeHTML(FONT_SANS) +
        '" font-size="10" font-weight="600" fill="' + statusColor + '">' +
        statusText + "</text>";

      // Optional telemetry line from nodesSnapshot
      if (rect.metricsLine) {
        html += '<text x="' + num(rect.x + 12) + '" y="' + num(rect.y + 52) +
          '" font-family="' + escapeHTML(FONT_MONO) +
          '" font-size="10" fill="var(--text-subtle, #636363)">' +
          escapeHTML(clip(rect.metricsLine, 38)) + "</text>";
      }

      html += '<line x1="' + num(rect.x + 10) + '" y1="' + num(rect.y + rect.headerH - 2) +
        '" x2="' + num(rect.x + rect.w - 10) + '" y2="' + num(rect.y + rect.headerH - 2) +
        '" stroke="var(--border, #e0e0e0)" stroke-width="1"></line>';

      if (machine.agentOrder.length === 0) {
        html += '<text x="' + num(rect.x + 12) + '" y="' + num(rect.y + rect.headerH + 20) +
          '" font-family="' + escapeHTML(FONT_SANS) +
          '" font-size="11" fill="var(--text-muted, #535353)">No providers</text>';
      } else {
        for (var a = 0; a < machine.agentOrder.length; a++) {
          var ag = machine.agentOrder[a];
          var key = agentKey(machine.runner, ag.provider);
          var pos = agentPos[key];
          if (!pos) continue;

          var isActive = ag.role !== "idle";
          var badge = agentBadge(machine, ag, benched);
          var detail = ag.model || (ag.task_id && (names[ag.task_id] || ag.task_id));
          var accent = brandAccent(ag.brand);
          var agFill = isActive ? "var(--surface-2, #f8f8f8)" : "var(--surface, #ffffff)";
          var agStroke = isActive ? accent : "var(--border, #e0e0e0)";
          var roleFill = ag.role === "review"
            ? "rgba(124, 58, 237, 0.12)"
            : (isActive ? "rgba(37, 99, 235, 0.12)" : "var(--surface-3, #ededed)");
          var roleColor = ag.role === "review"
            ? "#7c3aed"
            : (isActive ? "#2563eb" : "var(--text-muted, #535353)");

          html += '<g class="agent-graph-agent" data-agent="' + escapeHTML(key) +
            '" data-provider="' + escapeHTML(ag.provider) +
            '" data-role="' + escapeHTML(ag.role) + '"' +
            (ag.task_id ? ' data-task="' + escapeHTML(ag.task_id) + '"' : "") + ">" +
            '<rect x="' + num(pos.x) + '" y="' + num(pos.y) +
            '" width="' + num(pos.w) + '" height="' + num(pos.h) +
            '" rx="6" fill="' + agFill + '" stroke="' + agStroke +
            '" stroke-width="' + (isActive ? "1.5" : "1") + '"></rect>' +
            '<g transform="translate(' + num(pos.x + 9) + "," + num(pos.y + 14) + ')">' +
            providerIcon(ag.brand) + "</g>" +
            '<text x="' + num(pos.x + 31) + '" y="' + num(pos.y + (detail ? 19 : 26)) +
            '" font-family="' + escapeHTML(FONT_SANS) +
            '" font-size="12" font-weight="600" fill="var(--text, #171717)">' +
            escapeHTML(clip(providerLabel(ai, ag.provider), 22)) + "</text>";

          if (detail) {
            html += '<text x="' + num(pos.x + 31) + '" y="' + num(pos.y + 34) +
              '" font-family="' + escapeHTML(FONT_MONO) +
              '" font-size="10.5" fill="var(--text-muted, #535353)">' +
              escapeHTML(clip(detail, 24)) + "</text>";
          }

          var roleBadgeW = 54;
          var roleBadgeX = pos.x + pos.w - 8 - roleBadgeW;
          var roleBadgeY = pos.y + 13;
          html += '<rect x="' + num(roleBadgeX) + '" y="' + num(roleBadgeY) +
            '" width="' + num(roleBadgeW) + '" height="18" rx="4" fill="' + roleFill + '"></rect>' +
            '<text x="' + num(roleBadgeX + roleBadgeW / 2) + '" y="' + num(roleBadgeY + 12.5) +
            '" text-anchor="middle" font-family="' + escapeHTML(FONT_MONO) +
            '" font-size="10" font-weight="600" fill="' + roleColor + '">' +
            escapeHTML(badge) + "</text></g>";
        }
      }

      html += "</g>";
    }

    html += "</g>";
    return html;
  }

  function renderEdges(routedEdges, names, qPos) {
    var html = '<g class="agent-graph-edges">';

    for (var i = 0; i < routedEdges.length; i++) {
      var item = routedEdges[i];
      var edge = item.edge;
      var stroke = "#2563eb";
      var markerId = "ag-arrow-work";
      var strokeWidth = "2";
      var dash = "";
      var opacity = "1";

      if (edge.kind === "writer-to-reviewer") {
        if (!edge.active) {
          stroke = edge.crossModel ? "#7c3aed" : "#64748b";
          markerId = edge.crossModel ? "ag-arrow-cross" : "ag-arrow-ready";
          strokeWidth = "1.5";
          dash = ' stroke-dasharray="5 4"';
          opacity = "0.78";
        } else if (edge.crossModel) {
          stroke = "#7c3aed";
          markerId = "ag-arrow-cross";
          strokeWidth = "2.25";
        } else {
          stroke = "#1d6a45";
          markerId = "ag-arrow-review";
          strokeWidth = "2";
        }
      } else if (edge.kind === "queue-to-reviewer") {
        stroke = "#1d6a45";
        markerId = "ag-arrow-review";
        strokeWidth = "2";
      }

      // Above or below the queue there is room for a long name; beside it there is not.
      var fullName = names[edge.taskId] || edge.taskId;
      var clear = item.labelY < qPos.y - 10 || item.labelY > qPos.y + qPos.h + 10;
      var labelText = clip(fullName, clear ? 44 : 20) + (edge.crossModel ? " \u21c4" : "");
      var pillW = Math.max(44, Math.min(clear ? 300 : 168, labelText.length * 6.2 + 16));
      var pillH = 18;
      var pillX = item.labelX - pillW / 2;
      var pillY = item.labelY - pillH / 2;

      html += '<g class="agent-graph-edge" data-edge="' + escapeHTML(edge.kind) +
        '" data-task="' + escapeHTML(edge.taskId) +
        '" data-status="' + escapeHTML(edge.status) + '"' +
        (edge.crossModel ? ' data-cross-model="true"' : ' data-cross-model="false"') + ">" +
        '<path d="' + item.pathD + '" fill="none" stroke="' + stroke +
        '" stroke-width="' + strokeWidth + '"' + dash +
        ' opacity="' + opacity + '" stroke-linecap="round" marker-end="url(#' + markerId + ')"></path>' +
        '<rect x="' + num(pillX) + '" y="' + num(pillY) +
        '" width="' + num(pillW) + '" height="' + num(pillH) +
        '" rx="9" fill="var(--surface, #ffffff)" stroke="' + stroke +
        '" stroke-width="1" opacity="' + (edge.active ? "0.98" : "0.9") + '"></rect>' +
        '<text x="' + num(item.labelX) + '" y="' + num(item.labelY + 3.5) +
        '" text-anchor="middle" font-family="' + escapeHTML(FONT_SANS) +
        '" font-size="10.5" font-weight="600" fill="' + stroke + '">' +
        escapeHTML(labelText) + "</text><title>" + escapeHTML(fullName + " (" + edge.taskId + ")") + "</title></g>";
    }

    html += "</g>";
    return html;
  }

  function emptyBlock() {
    return '<div class="card agent-graph-empty"><p class="muted">No agent topology data</p></div>';
  }

  function render(agentsSnapshot, nodesSnapshot, now) {
    var current = isFiniteNumber(now) ? now : Date.now() / 1000;
    try {
      if (!isObject(agentsSnapshot) || !Array.isArray(agentsSnapshot.fleets)) {
        return emptyBlock();
      }
      var validFleets = agentsSnapshot.fleets.filter(isObject);
      if (validFleets.length === 0) {
        return emptyBlock();
      }

      var nodeMap = indexNodes(nodesSnapshot);
      var counts = aggregateCounts(validFleets);
      var machines = collectMachines(validFleets, nodeMap, agentsSnapshot.ai);
      var names = taskNames(validFleets);
      var layout = computeLayout(machines);
      var edges = collectEdges(validFleets, layout.agentPos);
      var routedEdges = routeEdges(edges, layout.agentPos, layout.qPos);

      var minY = 0;
      var maxY = layout.baseH;
      for (var i = 0; i < routedEdges.length; i++) {
        if (routedEdges[i].minY - 16 < minY) minY = routedEdges[i].minY - 16;
        if (routedEdges[i].maxY + 16 > maxY) maxY = routedEdges[i].maxY + 16;
      }
      var vbY = Math.floor(minY);
      var vbH = Math.ceil(maxY - vbY);

      var staleNote = "";
      if (isFiniteNumber(agentsSnapshot.generated_at) && current - agentsSnapshot.generated_at > STALE_AFTER) {
        staleNote = '<p class="muted">Stale: snapshot is ' +
          escapeHTML(duration(current - agentsSnapshot.generated_at)) + " old.</p>";
      }

      // Paint order: defs -> queue hub -> machine boxes -> edges (on top so
      // arrowheads and same-machine edges are never hidden behind opaque boxes).
      var svg = '<svg class="agent-graph-svg" viewBox="0 ' + num(vbY) + " " + num(SVG_W) + " " + num(vbH) +
        '" role="img" aria-label="Agent topology graph" style="width:100%;height:auto;display:block;max-width:100%;">' +
        renderDefs() +
        renderQueueNode(layout.qPos, counts) +
        renderMachines(layout.machineRects, layout.agentPos, agentsSnapshot.ai, benchedProviders(validFleets), names) +
        renderEdges(routedEdges, names, layout.qPos) +
        "</svg>";

      return '<div class="agent-graph">' + staleNote + svg + "</div>";
    } catch (error) {
      return emptyBlock();
    }
  }

  globalThis.AgentGraph = {
    render: render,
    providerBrand: providerBrand,
    providerIcon: providerIcon
  };
})();
