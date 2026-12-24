/* Which AI does each fleet job, and what it can be swapped to.
 *
 * Loads without touching the DOM. Exposes:
 *   globalThis.AgentJobs.render(ai, fleets) -> HTML string
 *
 * Everything comes from the "ai" block of the fleet snapshot: `defaults` and
 * `projects` hold the settings, `catalog` says which models may do which job.
 * Only named fields are drawn, and every one of them is escaped.
 */
(function () {
  "use strict";

  // Wording and order only. A job the fleet adds later is still shown.
  var JOB_NOTES = {
    boss: "the chat you talk to",
    worker: "writes the tasks",
    critic: "reviews them"
  };
  // What the queue calls the jobs that run on fleet machines.
  var QUEUE_KINDS = { worker: ["worker", "work"], critic: ["review", "critic"] };

  var NOT_READY = "not ready on any machine";

  function isObject(value) {
    return typeof value === "object" && value !== null && !Array.isArray(value);
  }

  function has(object, key) {
    return Object.prototype.hasOwnProperty.call(object, key);
  }

  function name(value) {
    return typeof value === "string" ? value.trim() : "";
  }

  function escapeHTML(value) {
    return name(value).replace(/[&<>"']/g, function (char) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[char];
    });
  }

  function list(value) {
    return Array.isArray(value) ? value : [];
  }

  function icon(provider) {
    var graph = globalThis.AgentGraph;
    return graph && typeof graph.providerIcon === "function" ? graph.providerIcon(provider) : "";
  }

  function label(catalog, provider) {
    var entry = has(catalog, provider) ? catalog[provider] : null;
    return (isObject(entry) && name(entry.label)) || provider;
  }

  function choice(entry) {
    if (!isObject(entry) || !name(entry.provider) || !name(entry.model)) return null;
    return { provider: name(entry.provider), model: name(entry.model), effort: name(entry.effort) };
  }

  function same(a, b) {
    return a.provider === b.provider && a.model === b.model && a.effort === b.effort;
  }

  function jobNames(defaults) {
    var known = Object.keys(JOB_NOTES).filter(function (job) { return has(defaults, job); });
    return known.concat(Object.keys(defaults).filter(function (job) { return !has(JOB_NOTES, job); }));
  }

  function describe(catalog, ai) {
    return '<span class="agent-ai">' + icon(ai.provider) + "<span><strong>" + escapeHTML(ai.model) + "</strong>" +
      '<span class="muted">' + escapeHTML(label(catalog, ai.provider)) +
      (ai.effort ? " · " + escapeHTML(ai.effort) + " effort" : "") + "</span></span></span>";
  }

  // The chat runs on one machine; the other jobs run wherever the queue has a
  // machine. True or false when the fleet says so, null when it does not.
  function isReady(job, provider, ai, fleets) {
    if (isObject(ai.chat) && name(ai.chat.role) === job) {
      return Array.isArray(ai.chat.providers) ? ai.chat.providers.indexOf(provider) >= 0 : null;
    }
    if (!has(QUEUE_KINDS, job)) return null;
    var valid = list(fleets).filter(isObject);
    var known = valid.some(function (fleet) { return list(fleet.runners).some(isObject); });
    if (!known) return null;
    var benched = valid.some(function (fleet) {
      return list(fleet.benches).some(function (bench) {
        return isObject(bench) && name(bench.provider) === provider;
      });
    });
    return !benched && runnersOf(valid).some(function (runner) {
      return runner.paused !== true && list(runner.providers).indexOf(provider) >= 0;
    });
  }

  function swaps(job, current, ai, catalog, fleets) {
    var rows = Object.keys(catalog).map(function (provider) {
      var models = isObject(catalog[provider]) && isObject(catalog[provider].models) ? catalog[provider].models : {};
      var names = Object.keys(models).filter(function (model) {
        return isObject(models[model]) && list(models[model].roles).indexOf(job) >= 0 &&
          !(provider === current.provider && model === current.model);
      });
      if (!names.length) return "";
      var off = isReady(job, provider, ai, fleets) === false;
      return '<li data-swap="' + escapeHTML(provider) + '" data-ready="' + !off + '"><details>' +
        '<summary data-swap-key="' + escapeHTML(job + "/" + provider) + '">' + icon(provider) +
        "<span>" + escapeHTML(label(catalog, provider)) +
        (off ? '<span class="muted">' + NOT_READY + "</span>" : "") + "</span></summary><ul>" +
        names.map(function (model) { return "<li>" + escapeHTML(model) + "</li>"; }).join("") +
        "</ul></details></li>";
    }).join("");
    return "<h4>Can be swapped to</h4>" +
      (rows ? '<ul class="agent-swaps">' + rows + "</ul>" : '<p class="muted">Nothing else in the catalog.</p>');
  }

  function overrides(catalog, projects, job, current) {
    var rows = Object.keys(projects).map(function (project) {
      var own = isObject(projects[project]) && has(projects[project], job) ? choice(projects[project][job]) : null;
      if (!own || same(own, current)) return "";
      return '<li data-project="' + escapeHTML(project) + '"><span class="mono">' + escapeHTML(project) + "</span>" +
        describe(catalog, own) + "</li>";
    }).join("");
    return rows ? '<h4>Different for</h4><ul class="agent-overrides">' + rows + "</ul>" : "";
  }

  function runnersOf(fleets) {
    return list(fleets).reduce(function (all, fleet) {
      return all.concat(isObject(fleet) ? list(fleet.runners).filter(isObject) : []);
    }, []).filter(function (runner) { return runner.online !== false; });
  }

  function working(job, ai, runners) {
    if (isObject(ai.chat) && name(ai.chat.role) === job) return list(ai.chat.active).length > 0;
    var kinds = has(QUEUE_KINDS, job) ? QUEUE_KINDS[job] : [];
    return runners.some(function (runner) {
      return list(runner.active_attempts).concat(runner.task_id ? [runner] : []).some(function (attempt) {
        return isObject(attempt) && kinds.indexOf(name(attempt.kind)) >= 0;
      });
    });
  }

  function render(ai, fleets) {
    var block = isObject(ai) ? ai : {};
    var defaults = isObject(block.defaults) ? block.defaults : {};
    var catalog = isObject(block.catalog) ? block.catalog : {};
    var projects = isObject(block.projects) ? block.projects : {};
    var runners = runnersOf(fleets);
    var cards = jobNames(defaults).map(function (job) {
      var current = choice(defaults[job]);
      if (!current) return "";
      var busy = working(job, block, runners);
      return '<li class="agent-job" data-job="' + escapeHTML(job) + '" data-working="' + busy + '">' +
        "<header><h3>" + escapeHTML(job) + "</h3>" +
        (has(JOB_NOTES, job) ? '<span class="muted">' + JOB_NOTES[job] + "</span>" : "") +
        (busy ? '<span class="pill ok">working now</span>' : "") + "</header>" +
        describe(catalog, current) +
        (isReady(job, current.provider, block, fleets) === false ? '<span class="pill warn">' + NOT_READY + "</span>" : "") +
        overrides(catalog, projects, job, current) + swaps(job, current, block, catalog, fleets) + "</li>";
    }).join("");
    if (!cards) return '<p class="muted agent-jobs-empty">The fleet is not sending its AI settings yet.</p>';
    return '<ol class="agent-jobs">' + cards + "</ol>";
  }

  globalThis.AgentJobs = { render: render };
})();
