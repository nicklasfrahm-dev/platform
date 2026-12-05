// Client-side conveniences for the up UI. All data is rendered by the server
// and streamed via server-sent events; this script only enhances it.
(function () {
  "use strict";

  // Connection state of the event stream, shown in the sidebar.
  function setConnection(state) {
    document.body.dataset.connection = state;
  }

  var watching = null;

  document.addEventListener("htmx:sseOpen", function () {
    setConnection("live");
  });

  // The browser reconnects an event source on its own without another open
  // event, so watch the source until it is open again.
  document.addEventListener("htmx:sseError", function (event) {
    setConnection("reconnecting");

    var source = event.detail && event.detail.source;
    if (!source || watching) {
      return;
    }

    watching = setInterval(function () {
      if (source.readyState === EventSource.OPEN) {
        setConnection("live");
      }

      if (source.readyState !== EventSource.CONNECTING) {
        clearInterval(watching);
        watching = null;
      }
    }, 1000);
  });

  // Search fields filter the table rows inside the element selected by
  // their data-filter attribute.
  function applyFilter(input) {
    var target = document.querySelector(input.dataset.filter);
    if (!target) {
      return;
    }

    var query = input.value.trim().toLowerCase();
    var visible = 0;

    target.querySelectorAll("tbody tr").forEach(function (row) {
      var match = row.textContent.toLowerCase().indexOf(query) !== -1;
      row.hidden = !match;
      if (match) {
        visible++;
      }
    });

    var empty = target.querySelector("[data-filter-empty]");
    if (empty) {
      empty.hidden = visible > 0;
    }
  }

  function applyFilters() {
    document.querySelectorAll("[data-filter]").forEach(applyFilter);
  }

  document.addEventListener("input", function (event) {
    if (event.target.matches("[data-filter]")) {
      applyFilter(event.target);
    }
  });

  // Press "/" to focus the search field of the page, Escape to clear it.
  document.addEventListener("keydown", function (event) {
    var input = document.querySelector("[data-filter]");
    if (!input) {
      return;
    }

    var typing = event.target.matches("input, textarea, select, [contenteditable]");
    if (event.key === "/" && !typing && !event.metaKey && !event.ctrlKey) {
      event.preventDefault();
      input.focus();
      input.select();
    } else if (event.key === "Escape" && event.target === input) {
      input.value = "";
      applyFilter(input);
      input.blur();
    }
  });

  // Timestamps are rendered as absolute times and shown relative to now.
  var formatters = {
    long: new Intl.RelativeTimeFormat(undefined, { numeric: "auto" }),
    short: new Intl.RelativeTimeFormat(undefined, { numeric: "auto", style: "short" }),
  };
  var units = [
    ["year", 31536000],
    ["month", 2592000],
    ["week", 604800],
    ["day", 86400],
    ["hour", 3600],
    ["minute", 60],
    ["second", 1],
  ];

  function relative(date, style) {
    var formatter = formatters[style] || formatters.long;
    var seconds = (date.getTime() - Date.now()) / 1000;
    for (var i = 0; i < units.length; i++) {
      var unit = units[i];
      if (Math.abs(seconds) >= unit[1] || unit[0] === "second") {
        return formatter.format(Math.round(seconds / unit[1]), unit[0]);
      }
    }
  }

  function updateTimestamps() {
    document.querySelectorAll("time[data-relative]").forEach(function (element) {
      var date = new Date(element.dateTime);
      if (isNaN(date.getTime())) {
        return;
      }

      element.textContent = relative(date, element.dataset.relative);
      element.title = date.toLocaleString();
    });
  }

  // Re-apply enhancements whenever the server swaps in new content.
  document.addEventListener("htmx:sseMessage", function () {
    setConnection("live");
    applyFilters();
    updateTimestamps();
  });

  setInterval(updateTimestamps, 15000);
})();
