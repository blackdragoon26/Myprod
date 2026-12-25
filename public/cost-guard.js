/* Pure renderer for OCI Always Free Cost Guard telemetry.
 *
 * Loads without touching the DOM. Exposes:
 *   globalThis.CostGuard = { render, FREE_LIMITS, DEFAULT_ACCOUNTS }
 * Everything render emits is HTML-escaped, so hostile hostnames, months, and
 * interface names stay inert. Malformed snapshots degrade cleanly without
 * throwing or emitting NaN/undefined/[object Object]/>null<.
 */
(function () {
  "use strict";

  var GB = 1024 * 1024 * 1024;
  var TB = GB * 1024;
  var STALE_AFTER = 120;
  var MONTHS = [
    "Jan", "Feb", "Mar", "Apr", "May", "Jun",
    "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"
  ];

  var FREE_LIMITS = Object.freeze({
    ocpu_hours_month: 3000,
    gb_hours_month: 18000,
    disk_gb: 200,
    egress_tb_month: 10
  });

  var DEFAULT_ACCOUNTS = Object.freeze({
    blackdragoon: Object.freeze({
      region: "Hyderabad",
      hosts: Object.freeze(["openclaw-server", "oracle-worker-1"])
    }),
    jassss: Object.freeze({
      region: "Mumbai",
      hosts: Object.freeze(["oracle-main"])
    })
  });

  function isObject(value) {
    return typeof value === "object" && value !== null && !Array.isArray(value);
  }

  function isFiniteNumber(value) {
    return typeof value === "number" && Number.isFinite(value);
  }

  function nonNegative(value) {
    return isFiniteNumber(value) && value >= 0 ? value : null;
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

  function addCommas(numStr) {
    var parts = numStr.split(".");
    parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    return parts.join(".");
  }

  function trimDecimals(fixedStr) {
    if (fixedStr.indexOf(".") < 0) return fixedStr;
    return fixedStr.replace(/\.?0+$/, "");
  }

  function formatNumber(value, maxDecimals) {
    if (!isFiniteNumber(value)) return "0";
    var decimals = isFiniteNumber(maxDecimals) ? maxDecimals : 1;
    var rounded = Math.abs(value - Math.round(value)) < 1e-9
      ? String(Math.round(value))
      : trimDecimals(value.toFixed(decimals));
    return addCommas(rounded);
  }

  function formatPercent(value) {
    if (!isFiniteNumber(value) || value < 0) return "0%";
    return value.toFixed(1) + "%";
  }

  function clampPercent(value) {
    if (!isFiniteNumber(value) || value < 0) return 0;
    if (value > 100) return 100;
    return value;
  }

  function formatEgress(bytes) {
    var safe = nonNegative(bytes);
    if (safe === null || safe === 0) return "0 GB";
    if (safe >= TB) {
      return addCommas(trimDecimals((safe / TB).toFixed(2))) + " TB";
    }
    var gb = safe / GB;
    if (gb >= 0.01) {
      return addCommas(trimDecimals(gb.toFixed(gb >= 10 ? 1 : 2))) + " GB";
    }
    return "< 0.01 GB";
  }

  function formatSpend(amount) {
    if (!isFiniteNumber(amount) || amount < 0) return "0.00";
    var fixed2 = amount.toFixed(2);
    if (Math.abs(amount - Number(fixed2)) > 1e-9) {
      return addCommas(trimDecimals(amount.toFixed(4)));
    }
    return addCommas(fixed2);
  }

  function mergeLimits(custom) {
    var src = isObject(custom) ? custom : {};
    return {
      ocpu_hours_month: isFiniteNumber(src.ocpu_hours_month) && src.ocpu_hours_month > 0
        ? src.ocpu_hours_month : FREE_LIMITS.ocpu_hours_month,
      gb_hours_month: isFiniteNumber(src.gb_hours_month) && src.gb_hours_month > 0
        ? src.gb_hours_month : FREE_LIMITS.gb_hours_month,
      disk_gb: isFiniteNumber(src.disk_gb) && src.disk_gb > 0
        ? src.disk_gb : FREE_LIMITS.disk_gb,
      egress_tb_month: isFiniteNumber(src.egress_tb_month) && src.egress_tb_month > 0
        ? src.egress_tb_month : FREE_LIMITS.egress_tb_month
    };
  }

  function normalizeAccounts(accountsOption) {
    var source = accountsOption !== undefined ? accountsOption : DEFAULT_ACCOUNTS;
    var list = [];
    if (Array.isArray(source)) {
      for (var i = 0; i < source.length; i++) {
        var item = source[i];
        if (!isObject(item)) continue;
        var name = typeof item.name === "string" && item.name.trim()
          ? item.name.trim()
          : (typeof item.account === "string" && item.account.trim() ? item.account.trim() : "");
        if (!name) continue;
        var hosts = Array.isArray(item.hosts) ? item.hosts.filter(function (h) {
          return typeof h === "string" && h.trim().length > 0;
        }).map(function (h) { return h.trim(); }) : [];
        list.push({
          name: name,
          region: typeof item.region === "string" && item.region.trim() ? item.region.trim() : "unknown",
          hosts: hosts
        });
      }
      return list;
    }
    if (isObject(source)) {
      var keys = Object.keys(source);
      for (var k = 0; k < keys.length; k++) {
        var accountName = keys[k];
        var cfg = source[accountName];
        if (!isObject(cfg)) continue;
        var cfgHosts = Array.isArray(cfg.hosts) ? cfg.hosts.filter(function (h) {
          return typeof h === "string" && h.trim().length > 0;
        }).map(function (h) { return h.trim(); }) : [];
        list.push({
          name: accountName,
          region: typeof cfg.region === "string" && cfg.region.trim() ? cfg.region.trim() : "unknown",
          hosts: cfgHosts
        });
      }
      return list;
    }
    return normalizeAccounts(DEFAULT_ACCOUNTS);
  }

  function resolveCalendarMonth(monthStr, nowSec) {
    if (typeof monthStr === "string") {
      var match = /^(\d{4})-(\d{2})$/.exec(monthStr.trim());
      if (match) {
        var y = Number(match[1]);
        var m = Number(match[2]) - 1;
        if (m >= 0 && m <= 11) {
          return { year: y, monthIndex: m };
        }
      }
    }
    var date = new Date(nowSec * 1000);
    if (!Number.isFinite(date.getTime())) {
      date = new Date(0);
    }
    return {
      year: date.getUTCFullYear(),
      monthIndex: date.getUTCMonth()
    };
  }

  function isMonth(value) {
    return /^\d{4}-(0[1-9]|1[0-2])$/.test(value);
  }

  function formatYearMonth(cal) {
    var m = cal.monthIndex + 1;
    return cal.year + "-" + (m < 10 ? "0" + m : String(m));
  }

  var COST_GUARD_STYLE =
    "<style data-cost-guard-style>" +
    ".cost-guard-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(320px,1fr));gap:16px}" +
    ".cost-card{display:flex;flex-direction:column;gap:14px;padding:16px 18px;border:1px solid var(--border,#e2e8f0);border-radius:12px;background:var(--surface,#fff)}" +
    ".cost-card .card-head{display:flex;flex-direction:column;gap:8px}" +
    ".cost-card .card-head h3{margin:0;font-size:16px;line-height:1.3}" +
    ".cost-card .card-head p{margin:4px 0 0;font-size:12px}" +
    ".cost-card .actions{display:flex;flex-wrap:wrap;gap:6px;align-items:center}" +
    ".cost-card .pill{display:inline-flex;align-items:center;padding:3px 9px;border-radius:999px;font-size:11px;font-weight:600;line-height:1.3;border:1px solid transparent;white-space:nowrap}" +
    ".cost-card .pill.ok{background:var(--ok-bg,#ecfdf5);color:var(--ok,#065f46);border-color:var(--ok-border,#a7f3d0)}" +
    ".cost-card .pill.warn{background:var(--warn-bg,#fffbeb);color:var(--warn,#92400e);border-color:var(--warn-border,#fde68a)}" +
    ".cost-card .pill.bad{background:var(--bad-bg,#fef2f2);color:var(--bad,#991b1b);border-color:var(--bad-border,#fecaca)}" +
    ".cost-card .cost-alert-banner{margin:0;padding:8px 10px;border-radius:8px;background:#fef2f2;color:#991b1b;border:1px solid #fecaca;font-size:12px}" +
    ".cost-card .node-stat-list{display:flex;flex-direction:column;gap:12px}" +
    ".cost-card .resource-line{display:flex;flex-direction:column;gap:5px}" +
    ".cost-card .resource-copy{display:flex;justify-content:space-between;align-items:baseline;gap:12px;font-size:13px;line-height:1.4}" +
    ".cost-card .resource-copy span{color:var(--text-muted,#475569)}" +
    ".cost-card .resource-copy strong{font-weight:600;text-align:right}" +
    ".cost-card .meter{width:100%;height:8px;border-radius:999px;background:var(--surface-2,#e2e8f0);overflow:hidden}" +
    ".cost-card .meter>span{display:block;height:100%;border-radius:999px;background:#10b981;transition:width .25s ease}" +
    ".cost-card .meter>span.warn{background:#f59e0b}" +
    ".cost-card .meter>span.bad{background:#ef4444}" +
    ".cost-card .cost-card-footer{margin-top:4px;padding-top:10px;border-top:1px solid var(--border,#e2e8f0);font-size:11px;line-height:1.4}" +
    "</style>";

  function extractNodeMetrics(node, nowSec) {
    var hasCostGuard = isObject(node.cost_guard);
    var cg = hasCostGuard ? node.cost_guard : {};
    var ocpu = nonNegative(cg.ocpu_count);
    if (ocpu === null) ocpu = nonNegative(node.cpu_count);
    if (ocpu === null) ocpu = 0;

    var ramGb = nonNegative(cg.ram_gb);
    if (ramGb === null && nonNegative(node.mem_total) !== null) {
      ramGb = node.mem_total / GB;
    }
    if (ramGb === null) ramGb = 0;

    var diskGb = nonNegative(cg.disk_gb);
    if (diskGb === null && nonNegative(node.disk_total) !== null) {
      diskGb = node.disk_total / GB;
    }
    if (diskGb === null) diskGb = 0;

    var uptimeHours = nonNegative(cg.uptime_hours_month);
    if (uptimeHours === null) uptimeHours = nonNegative(cg.uptime_hours);
    var hasUptimeCounter = uptimeHours !== null;
    if (uptimeHours === null) uptimeHours = 0;

    var egressBytes = nonNegative(cg.egress_bytes_month);
    var hasEgressCounter = egressBytes !== null;
    if (egressBytes === null) egressBytes = 0;

    var iface = typeof cg.egress_iface === "string" && cg.egress_iface.trim()
      ? cg.egress_iface.trim() : "";

    var month = typeof cg.month === "string" && cg.month.trim()
      ? cg.month.trim() : "";

    var monthSpend = nonNegative(cg.month_spend);
    var freeLimitsChanged = cg.free_limits_changed === true;

    var stale = node.stale === true ||
      (isFiniteNumber(node.last_seen) && nowSec - node.last_seen > STALE_AFTER);

    var ocpuHours = uptimeHours * ocpu;
    var gbHours = uptimeHours * ramGb;

    return {
      hostname: typeof node.hostname === "string" ? node.hostname.trim() : "unknown",
      hasCostGuard: hasCostGuard,
      hasUptimeCounter: hasUptimeCounter,
      hasEgressCounter: hasEgressCounter,
      ocpu: ocpu,
      ramGb: ramGb,
      diskGb: diskGb,
      uptimeHours: uptimeHours,
      ocpuHours: isFiniteNumber(ocpuHours) ? ocpuHours : 0,
      gbHours: isFiniteNumber(gbHours) ? gbHours : 0,
      egressBytes: egressBytes,
      iface: iface,
      month: month,
      monthSpend: monthSpend,
      freeLimitsChanged: freeLimitsChanged,
      stale: stale
    };
  }

  function meterClass(pct, warnAt, critAt) {
    if (pct >= critAt) return "bad";
    if (pct >= warnAt) return "warn";
    return "";
  }

  function renderAlertBadge(alert) {
    var pillTone = alert.severity === "critical" ? "bad" : "warn";
    return '<span class="pill ' + pillTone + '" data-alert="' + escapeHTML(alert.id) +
      '" data-severity="' + escapeHTML(alert.severity) + '">' +
      escapeHTML(alert.label) + "</span>";
  }

  function renderAccountCard(account, matchedNodes, nowSec, limits) {
    var metrics = matchedNodes.map(function (node) {
      return extractNodeMetrics(node, nowSec);
    });

    var hasNodes = metrics.length > 0;
    var hasUptimeCounters = false;
    var hasEgressCounters = false;
    var totalOcpu = 0;
    var totalRamGb = 0;
    var totalDiskGb = 0;
    var totalOcpuHours = 0;
    var totalGbHours = 0;
    var totalEgressBytes = 0;
    var totalSpend = 0;
    var hasSpend = false;
    var freeLimitsChanged = false;
    var anyStale = false;
    var hostnames = [];
    var ifaces = [];
    var rawMonth = "";
    var oldHosts = [];

    // Counters start again each month. The card shows the newest month reported.
    for (var n = 0; n < metrics.length; n++) {
      if (isMonth(metrics[n].month) && metrics[n].month > rawMonth) rawMonth = metrics[n].month;
    }

    for (var i = 0; i < metrics.length; i++) {
      var m = metrics[i];
      totalOcpu += m.ocpu;
      totalRamGb += m.ramGb;
      totalDiskGb += m.diskGb;
      if (isMonth(m.month) && m.month !== rawMonth) {
        // The host has been offline since then, so its counters are not this month's.
        oldHosts.push(m.hostname + " (" + m.month + ")");
      } else {
        if (m.hasUptimeCounter) hasUptimeCounters = true;
        if (m.hasEgressCounter) hasEgressCounters = true;
        totalOcpuHours += m.ocpuHours;
        totalGbHours += m.gbHours;
        totalEgressBytes += m.egressBytes;
        if (m.monthSpend !== null) {
          totalSpend += m.monthSpend;
          hasSpend = true;
        }
      }
      if (m.freeLimitsChanged) freeLimitsChanged = true;
      if (m.stale) anyStale = true;
      hostnames.push(m.hostname);
      if (m.iface && ifaces.indexOf(m.iface) < 0) ifaces.push(m.iface);
    }

    var cal = resolveCalendarMonth(rawMonth, nowSec);
    var displayMonth = rawMonth || formatYearMonth(cal);
    var daysInMonth = new Date(Date.UTC(cal.year, cal.monthIndex + 1, 0)).getUTCDate();
    var monthHours = daysInMonth * 24;

    var ocpuPct = isFiniteNumber(totalOcpuHours / limits.ocpu_hours_month)
      ? (totalOcpuHours / limits.ocpu_hours_month) * 100 : 0;
    var gbPct = isFiniteNumber(totalGbHours / limits.gb_hours_month)
      ? (totalGbHours / limits.gb_hours_month) * 100 : 0;
    var computePct = Math.max(ocpuPct, gbPct);
    var diskPct = isFiniteNumber(totalDiskGb / limits.disk_gb)
      ? (totalDiskGb / limits.disk_gb) * 100 : 0;
    var egressTb = totalEgressBytes / TB;
    var egressPct = isFiniteNumber(egressTb / limits.egress_tb_month)
      ? (egressTb / limits.egress_tb_month) * 100 : 0;

    // Projected exhaustion at current shape
    var hoursUntilExhausted = null;
    if (totalOcpu > 0 || totalRamGb > 0) {
      var ocpuLimitHours = totalOcpu > 0 ? limits.ocpu_hours_month / totalOcpu : Infinity;
      var ramLimitHours = totalRamGb > 0 ? limits.gb_hours_month / totalRamGb : Infinity;
      var minHours = Math.min(ocpuLimitHours, ramLimitHours);
      if (isFiniteNumber(minHours)) {
        hoursUntilExhausted = minHours;
      }
    }

    var projectionText = "No active shape";
    var runsOutBeforeMonthEnd = false;
    var exhaustDaysLabel = "";
    var exhaustDateLabel = "";

    if (hoursUntilExhausted !== null) {
      var exhaustDays = hoursUntilExhausted / 24;
      exhaustDaysLabel = exhaustDays.toFixed(1);

      if (hoursUntilExhausted < monthHours) {
        runsOutBeforeMonthEnd = true;
        var exhaustTs = Date.UTC(cal.year, cal.monthIndex, 1, 0, 0, 0) +
          hoursUntilExhausted * 3600 * 1000;
        var exhaustDate = new Date(exhaustTs);
        exhaustDateLabel = Number.isFinite(exhaustDate.getTime())
          ? MONTHS[exhaustDate.getUTCMonth()] + " " + exhaustDate.getUTCDate()
          : "day " + exhaustDaysLabel;
        if (computePct >= 100) {
          projectionText = "Exhausted (shape cap day " + exhaustDaysLabel + " / ~" +
            exhaustDateLabel + " UTC)";
        } else {
          projectionText = "Runs out day " + exhaustDaysLabel + " (~" + exhaustDateLabel +
            " UTC) — before month end (" + daysInMonth + "d)";
        }
      } else {
        projectionText = "Covers full month (day " + exhaustDaysLabel + " / " +
          daysInMonth + "d)";
      }
    }

    // A VM that runs all month passes 90% of the pool and still stays free, so
    // high usage only matters when the hours left would push it over the limit.
    // Usage so far is included because the shape may have changed mid-month.
    var monthEnd = Date.UTC(cal.year, cal.monthIndex + 1, 1) / 1000;
    var hoursLeft = Math.max(0, Math.min(monthHours, (monthEnd - nowSec) / 3600));
    var willExceed = runsOutBeforeMonthEnd ||
      totalOcpuHours + totalOcpu * hoursLeft > limits.ocpu_hours_month ||
      totalGbHours + totalRamGb * hoursLeft > limits.gb_hours_month;

    // Evaluate alerts
    var alerts = [];

    if (freeLimitsChanged) {
      alerts.push({
        id: "free-limits-changed-critical",
        severity: "critical",
        label: "Oracle free-tier limits changed"
      });
    }

    if (hasSpend && totalSpend > 0) {
      alerts.push({
        id: "spend-critical",
        severity: "critical",
        label: "Bill $" + formatSpend(totalSpend)
      });
    }

    if (computePct >= 100) {
      alerts.push({
        id: "compute-critical",
        severity: "critical",
        label: "Compute pool exhausted (" + Math.round(computePct) + "%)"
      });
    } else if (willExceed && computePct >= 90) {
      alerts.push({
        id: "compute-critical",
        severity: "critical",
        label: "Compute " + Math.round(computePct) + "% of free pool"
      });
    } else if (willExceed && computePct >= 75) {
      alerts.push({
        id: "compute-warning",
        severity: "warning",
        label: "Compute " + Math.round(computePct) + "% of free pool"
      });
    }

    if (runsOutBeforeMonthEnd && computePct < 100) {
      alerts.push({
        id: "runout-warning",
        severity: "warning",
        label: "Runs out day " + exhaustDaysLabel + " (~" + exhaustDateLabel + ")"
      });
    }

    var egressCritTb = limits.egress_tb_month * 0.9;
    if (egressTb >= egressCritTb) {
      alerts.push({
        id: "egress-critical",
        severity: "critical",
        label: "Egress " + formatEgress(totalEgressBytes) + " / " +
          formatNumber(limits.egress_tb_month) + " TB"
      });
    } else if (egressPct >= 75) {
      alerts.push({
        id: "egress-warning",
        severity: "warning",
        label: "Egress " + formatEgress(totalEgressBytes) + " (" + Math.round(egressPct) + "%)"
      });
    }

    // This is the size of the disk, not how full it is, so only a disk bigger
    // than the free allowance is worth an alert.
    if (totalDiskGb > limits.disk_gb) {
      alerts.push({
        id: "disk-critical",
        severity: "critical",
        label: "Disk " + formatNumber(totalDiskGb) + " GB > " +
          formatNumber(limits.disk_gb) + " GB limit"
      });
    }

    if (!hasNodes) {
      alerts.push({
        id: "offline-warning",
        severity: "warning",
        label: "Offline / no telemetry"
      });
    } else if (anyStale) {
      alerts.push({
        id: "stale-warning",
        severity: "warning",
        label: "Stale telemetry"
      });
    }

    var overallSeverity = "ok";
    for (var a = 0; a < alerts.length; a++) {
      if (alerts[a].severity === "critical") {
        overallSeverity = "critical";
        break;
      }
      if (alerts[a].severity === "warning") {
        overallSeverity = "warning";
      }
    }

    var hostLabel = hasNodes
      ? hostnames.join(", ")
      : (account.hosts.length > 0 ? account.hosts.join(", ") + " (offline)" : "no host");
    var shapeLabel = formatNumber(totalOcpu) + " OCPU / " + formatNumber(totalRamGb) + " GB";
    var nicLabel = ifaces.length > 0 ? ifaces.join(", ") : "n/a";

    var badgesHtml = alerts.length > 0
      ? alerts.map(renderAlertBadge).join("")
      : '<span class="pill ok" data-severity="ok">Within Free Tier</span>';

    var bannerHtml = "";
    if (freeLimitsChanged) {
      bannerHtml += '<p class="cost-alert-banner" role="alert">' +
        "<strong>Warning:</strong> Oracle Always Free tier limits have changed. " +
        "Review OCI account limits and billing immediately.</p>";
    }

    if (oldHosts.length > 0) {
      bannerHtml += '<p class="muted" data-old-month>Not counted, last report is from an earlier month: ' +
        escapeHTML(oldHosts.join(", ")) + "</p>";
    }

    var spendRowHtml = "";
    if (hasSpend && totalSpend > 0) {
      spendRowHtml = '<div class="resource-line" data-metric="spend">' +
        '<div class="resource-copy">' +
        "<span>Monthly Spend</span>" +
        '<strong class="mono">$' + escapeHTML(formatSpend(totalSpend)) + "</strong>" +
        "</div></div>";
    }

    function computeMeterClass(pct) {
      return willExceed || pct >= 100 ? meterClass(pct, 75, 90) : "";
    }

    var diskMeterTone = totalDiskGb > limits.disk_gb ? "bad" : "";

    var ocpuValueText = hasNodes && !hasUptimeCounters
      ? "Awaiting host counter / " + formatNumber(limits.ocpu_hours_month) + " OCPU-h"
      : formatNumber(totalOcpuHours) + " / " + formatNumber(limits.ocpu_hours_month) +
        " OCPU-h (" + formatPercent(ocpuPct) + ")";
    var gbValueText = hasNodes && !hasUptimeCounters
      ? "Awaiting host counter / " + formatNumber(limits.gb_hours_month) + " GB-h"
      : formatNumber(totalGbHours) + " / " + formatNumber(limits.gb_hours_month) +
        " GB-h (" + formatPercent(gbPct) + ")";
    var egressValueText = hasNodes && !hasEgressCounters
      ? "Awaiting host counter / " + formatNumber(limits.egress_tb_month) + " TB"
      : formatEgress(totalEgressBytes) + " / " + formatNumber(limits.egress_tb_month) +
        " TB (" + formatPercent(egressPct) + ")";

    var html = '<section class="cost-card card" data-account="' + escapeHTML(account.name) +
      '" data-region="' + escapeHTML(account.region) +
      '" data-severity="' + escapeHTML(overallSeverity) + '">' +
      '<div class="card-head">' +
      "<div>" +
      "<h3>" + escapeHTML(account.name) + ' <span class="muted">\u00b7 ' +
      escapeHTML(account.region) + "</span></h3>" +
      '<p class="muted mono">' + escapeHTML(hostLabel) + " \u00b7 " +
      escapeHTML(shapeLabel) + " \u00b7 " + escapeHTML(displayMonth) + "</p>" +
      "</div>" +
      '<div class="actions">' + badgesHtml + "</div>" +
      "</div>" +
      bannerHtml +
      '<div class="node-stat-list">' +
      '<div class="resource-line" data-metric="ocpu-hours">' +
      '<div class="resource-copy">' +
      "<span>OCPU-hours</span>" +
      '<strong class="mono">' + escapeHTML(ocpuValueText) + "</strong>" +
      "</div>" +
      '<div class="meter"><span class="' + computeMeterClass(ocpuPct) +
      '" style="width:' + clampPercent(ocpuPct).toFixed(1) + '%"></span></div>' +
      "</div>" +
      '<div class="resource-line" data-metric="gb-hours">' +
      '<div class="resource-copy">' +
      "<span>Memory GB-hours</span>" +
      '<strong class="mono">' + escapeHTML(gbValueText) + "</strong>" +
      "</div>" +
      '<div class="meter"><span class="' + computeMeterClass(gbPct) +
      '" style="width:' + clampPercent(gbPct).toFixed(1) + '%"></span></div>' +
      "</div>" +
      '<div class="resource-line" data-metric="projection">' +
      '<div class="resource-copy">' +
      "<span>Projected exhaustion</span>" +
      '<strong class="mono">' + escapeHTML(projectionText) + "</strong>" +
      "</div></div>" +
      '<div class="resource-line" data-metric="disk">' +
      '<div class="resource-copy">' +
      "<span>Disk size</span>" +
      '<strong class="mono">' + escapeHTML(formatNumber(totalDiskGb)) + " / " +
      escapeHTML(formatNumber(limits.disk_gb)) + " GB (" +
      escapeHTML(formatPercent(diskPct)) + ")</strong>" +
      "</div>" +
      '<div class="meter"><span class="' + diskMeterTone +
      '" style="width:' + clampPercent(diskPct).toFixed(1) + '%"></span></div>' +
      "</div>" +
      '<div class="resource-line" data-metric="egress">' +
      '<div class="resource-copy">' +
      '<span>Monthly Egress <span class="mono">(' + escapeHTML(nicLabel) + ")</span></span>" +
      '<strong class="mono">' + escapeHTML(egressValueText) + "</strong>" +
      "</div>" +
      '<div class="meter"><span class="' + meterClass(egressPct, 75, 90) +
      '" style="width:' + clampPercent(egressPct).toFixed(1) + '%"></span></div>' +
      "</div>" +
      spendRowHtml +
      "</div>" +
      '<footer class="cost-card-footer muted">Always Free baseline: ' +
      escapeHTML(formatNumber(limits.ocpu_hours_month)) + " OCPU-h, " +
      escapeHTML(formatNumber(limits.gb_hours_month)) + " GB-h, " +
      escapeHTML(formatNumber(limits.disk_gb)) + " GB disk, " +
      escapeHTML(formatNumber(limits.egress_tb_month)) + " TB egress/mo</footer>" +
      "</section>";

    return html;
  }

  function emptyBlock() {
    return '<div class="card"><p class="muted">No Oracle cost guard data</p></div>';
  }

  function render(nodesSnapshot, now, options) {
    try {
      if (!isObject(nodesSnapshot) || !Array.isArray(nodesSnapshot.nodes)) {
        return emptyBlock();
      }
      var opts = isObject(options) ? options : {};
      var current = isFiniteNumber(now)
        ? now
        : (isFiniteNumber(nodesSnapshot.now) ? nodesSnapshot.now : Date.now() / 1000);
      var limits = mergeLimits(opts.limits);
      var accounts = normalizeAccounts(opts.accounts);
      if (accounts.length === 0) {
        return emptyBlock();
      }

      var validNodes = nodesSnapshot.nodes.filter(function (node) {
        return isObject(node) && typeof node.hostname === "string" && node.hostname.trim().length > 0;
      });

      var cards = accounts.map(function (account) {
        var matched = validNodes.filter(function (node) {
          return account.hosts.indexOf(node.hostname.trim()) >= 0;
        });
        return renderAccountCard(account, matched, current, limits);
      });

      return COST_GUARD_STYLE + '<div class="cost-guard-grid">' + cards.join("") + "</div>";
    } catch (error) {
      return emptyBlock();
    }
  }

  globalThis.CostGuard = {
    render: render,
    FREE_LIMITS: FREE_LIMITS,
    DEFAULT_ACCOUNTS: DEFAULT_ACCOUNTS
  };
})();
