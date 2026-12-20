// Client-side conveniences for the up UI. All data is rendered by the server
// and streamed via server-sent events; this script only enhances it.
(function () {
  "use strict";

  // Connection state of the event stream, shown in the sidebar.
  function setConnection(state) {
    document.body.dataset.connection = state;
  }

  // Morphing a streamed update would close the details that the viewer
  // opened, as the server never renders them open. Details marked with
  // data-keep-open stay open or closed as the viewer left them, and so do
  // the rows marked with data-keep-expanded, such as the runs of a cleanup
  // policy, which only the server's first rendering expands.
  if (window.Idiomorph) {
    window.Idiomorph.defaults.callbacks.beforeAttributeUpdated = function (name, node) {
      if (name === "open" && node.hasAttribute("data-keep-open")) {
        return false;
      }

      return !((name === "hidden" || name === "aria-expanded") && node.hasAttribute("data-keep-expanded"));
    };
  }

  var watching = null;

  // The event source of the page, closed when the page is left.
  var stream = null;

  document.addEventListener("htmx:sseOpen", function (event) {
    stream = (event.detail && event.detail.source) || stream;
    setConnection("live");
  });

  // Close the event stream when the page is left, so that it does not hold
  // on to a connection while the browser keeps the page in its back/forward
  // cache. Over HTTP/1.1, browsers only open a few connections per host, so
  // lingering streams would delay loading the next pages. Closing the source
  // does not trigger an error, so it is not reconnected.
  window.addEventListener("pagehide", function () {
    if (stream) {
      stream.close();
    }
  });

  // A page restored from the back/forward cache has neither an event stream
  // nor current data, so load it again.
  window.addEventListener("pageshow", function (event) {
    if (event.persisted) {
      location.reload();
    }
  });

  // The browser reconnects an event source on its own without another open
  // event, so watch the source until it is open again.
  document.addEventListener("htmx:sseError", function (event) {
    setConnection("reconnecting");

    var source = event.detail && event.detail.source;
    if (!source) {
      return;
    }

    stream = source;

    if (source.readyState === EventSource.CLOSED) {
      checkSession();
    }

    if (watching) {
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

  // The server closes event streams when the session ends and rejects them
  // afterwards. If the page is rejected too, reload it, which signs in again.
  var checking = false;

  function checkSession() {
    if (checking) {
      return;
    }

    checking = true;
    fetch(location.href, { method: "HEAD", cache: "no-store" })
      .then(function (response) {
        if (response.status === 401) {
          location.reload();
        }
      })
      .catch(function () {})
      .finally(function () {
        checking = false;
      });
  }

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

  // The search palette finds the pages and resources of the app. It lists the
  // pages right away and loads the resources from the server whenever it is
  // opened, as they change while the page is open. Its entries are filtered
  // here.
  var palette = document.querySelector("[data-search-palette]");

  function paletteResults() {
    return Array.prototype.slice.call(palette.querySelectorAll("[data-search-result]"));
  }

  function visibleResults() {
    return paletteResults().filter(function (result) {
      return !result.parentElement.hidden;
    });
  }

  function activeResult() {
    return palette.querySelector("[data-search-result].active");
  }

  function activate(result) {
    paletteResults().forEach(function (other) {
      other.classList.toggle("active", other === result);
      other.parentElement.setAttribute("aria-selected", String(other === result));
    });

    if (result) {
      result.scrollIntoView({ block: "nearest" });
    }
  }

  // Remembers the order of the server, which lists pages before resources.
  function indexResults() {
    paletteResults().forEach(function (result, index) {
      result.dataset.index = String(index);
    });
  }

  // Shows the entries that contain every word of the query. Entries whose
  // title starts with the first word come first, then the ones whose title
  // contains it, each in the order of the server. The active entry is kept if
  // it is still shown and keep is set, such as when the resources loaded.
  function filterResults(keep) {
    var input = palette.querySelector("[data-search-input]");
    var list = palette.querySelector("[data-search-results]");
    var terms = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    var active = keep && activeResult() ? activeResult().getAttribute("href") : null;

    var entries = paletteResults().map(function (result) {
      var title = result.dataset.title;
      var score = 2;

      if (terms.length === 0 || title.indexOf(terms[0]) === 0) {
        score = 0;
      } else if (title.indexOf(terms[0]) > 0) {
        score = 1;
      }

      return {
        result: result,
        score: score,
        index: Number(result.dataset.index),
        match: terms.every(function (term) {
          return result.dataset.search.indexOf(term) >= 0;
        }),
      };
    });

    entries.sort(function (a, b) {
      return a.score - b.score || a.index - b.index;
    });

    entries.forEach(function (entry) {
      entry.result.parentElement.hidden = !entry.match;
      list.appendChild(entry.result.parentElement);
    });

    var visible = visibleResults();
    var kept = visible.filter(function (result) {
      return result.getAttribute("href") === active;
    });

    palette.querySelector("[data-search-empty]").hidden = visible.length > 0;
    activate(kept[0] || visible[0] || null);
  }

  var loadingResults = false;

  function loadResults() {
    if (loadingResults) {
      return;
    }

    loadingResults = true;
    fetch(palette.dataset.searchUrl, { credentials: "same-origin", cache: "no-store" })
      .then(function (response) {
        if (!response.ok) {
          throw new Error("request failed");
        }

        return response.text();
      })
      .then(function (html) {
        palette.querySelector("[data-search-results]").innerHTML = html;
        indexResults();
        filterResults(true);
      })
      .catch(checkSession)
      .finally(function () {
        loadingResults = false;
      });
  }

  function openPalette() {
    if (palette.open) {
      return;
    }

    palette.showModal();
    palette.querySelector("[data-search-input]").select();
    filterResults(false);
    loadResults();
  }

  // Moves the active entry by offset among the visible ones.
  function move(offset) {
    var visible = visibleResults();
    var index = visible.indexOf(activeResult()) + offset;

    if (visible.length > 0) {
      activate(visible[(index + visible.length) % visible.length]);
    }
  }

  if (palette) {
    indexResults();

    // ⌘K is shown on Apple devices, Ctrl K elsewhere.
    var apple = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
    if (!apple) {
      document.querySelectorAll("[data-search-shortcut]").forEach(function (kbd) {
        kbd.textContent = "Ctrl K";
      });
    }

    document.addEventListener("keydown", function (event) {
      if ((event.metaKey || event.ctrlKey) && event.key && event.key.toLowerCase() === "k") {
        event.preventDefault();
        if (palette.open) {
          palette.close();
        } else {
          openPalette();
        }
      }
    });

    palette.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        move(event.key === "ArrowDown" ? 1 : -1);
      } else if (event.key === "Enter" && activeResult()) {
        event.preventDefault();
        location.href = activeResult().href;
      }
    });

    palette.addEventListener("input", function (event) {
      if (event.target.matches("[data-search-input]")) {
        filterResults(false);
      }
    });

    palette.addEventListener("mousemove", function (event) {
      var result = event.target.closest("[data-search-result]");
      if (result && result !== activeResult()) {
        activate(result);
      }
    });

    // Clicks on the backdrop target the dialog itself.
    palette.addEventListener("click", function (event) {
      if (event.target === palette) {
        palette.close();
      }
    });

    document.querySelectorAll("[data-search-open]").forEach(function (button) {
      button.addEventListener("click", openPalette);
    });
  }

  // Timestamps are rendered as absolute times and shown relative to now.
  var formatter = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  var units = [
    ["year", 31536000],
    ["month", 2592000],
    ["week", 604800],
    ["day", 86400],
    ["hour", 3600],
    ["minute", 60],
    ["second", 1],
  ];

  function relative(date) {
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

      element.textContent = relative(date);
      element.title = date.toLocaleString();
    });
  }

  // Tabs are links that set the tab query parameter. They are switched
  // without a reload and the URL is updated, so that reloads, links and the
  // back button keep the selected tab.
  function selectTab(group, id) {
    var tabs = group.querySelectorAll("[data-tab]");
    if (!group.querySelector('[data-tab="' + id + '"]')) {
      id = tabs.length ? tabs[0].dataset.tab : id;
    }

    tabs.forEach(function (tab) {
      var active = tab.dataset.tab === id;
      tab.classList.toggle("active", active);
      tab.setAttribute("aria-selected", String(active));
    });

    group.parentElement.querySelectorAll("[data-tab-panel]").forEach(function (panel) {
      panel.hidden = panel.dataset.tabPanel !== id;
    });
  }

  function syncTabs() {
    var id = new URLSearchParams(location.search).get("tab");
    document.querySelectorAll("[data-tabs]").forEach(function (group) {
      selectTab(group, id);
    });
  }

  document.addEventListener("click", function (event) {
    var tab = event.target.closest("[data-tabs] [data-tab]");
    if (!tab || event.metaKey || event.ctrlKey || event.shiftKey || event.button !== 0) {
      return;
    }

    event.preventDefault();

    var url = new URL(location.href);
    url.searchParams.set("tab", tab.dataset.tab);
    history.pushState(null, "", url);
    selectTab(tab.closest("[data-tabs]"), tab.dataset.tab);
  });

  window.addEventListener("popstate", syncTabs);

  // The inputs of a condition of a form, such as the number of days, are
  // only used while its checkbox is checked, so they are disabled otherwise.
  document.addEventListener("change", function (event) {
    var checkbox = event.target.closest("[data-condition]");
    if (!checkbox) {
      return;
    }

    checkbox
      .closest(".form-condition")
      .querySelectorAll("input:not([data-condition]), select, button")
      .forEach(function (input) {
        input.disabled = !checkbox.checked;
      });
  });

  // Dropdowns select one of a few options like a select element, following
  // the select-only combobox pattern of WAI-ARIA: the focus stays on the
  // button, which points at the active option with aria-activedescendant.
  function dropdownOptions(dropdown) {
    return Array.prototype.slice.call(dropdown.querySelectorAll('[role="option"]'));
  }

  function activateOption(dropdown, option) {
    dropdownOptions(dropdown).forEach(function (candidate) {
      candidate.toggleAttribute("data-active", candidate === option);
    });

    var trigger = dropdown.querySelector("[data-dropdown-trigger]");
    if (option) {
      trigger.setAttribute("aria-activedescendant", option.id);
      option.scrollIntoView({ block: "nearest" });
    } else {
      trigger.removeAttribute("aria-activedescendant");
    }
  }

  function openDropdown(dropdown) {
    var trigger = dropdown.querySelector("[data-dropdown-trigger]");
    if (trigger.disabled) {
      return;
    }

    closeDropdowns(dropdown);
    dropdown.querySelector("[data-dropdown-menu]").hidden = false;
    trigger.setAttribute("aria-expanded", "true");
    activateOption(dropdown, dropdown.querySelector('[aria-selected="true"]') || dropdownOptions(dropdown)[0]);
  }

  function closeDropdown(dropdown) {
    dropdown.querySelector("[data-dropdown-menu]").hidden = true;
    dropdown.querySelector("[data-dropdown-trigger]").setAttribute("aria-expanded", "false");
    activateOption(dropdown, null);
  }

  // closeDropdowns closes all open dropdowns but except.
  function closeDropdowns(except) {
    document.querySelectorAll("[data-dropdown]").forEach(function (dropdown) {
      if (dropdown !== except && !dropdown.querySelector("[data-dropdown-menu]").hidden) {
        closeDropdown(dropdown);
      }
    });
  }

  function selectOption(dropdown, option) {
    var input = dropdown.querySelector("[data-dropdown-value]");

    dropdownOptions(dropdown).forEach(function (candidate) {
      candidate.setAttribute("aria-selected", String(candidate === option));
    });

    dropdown.querySelector("[data-dropdown-label]").textContent = option.textContent.trim();

    if (input.value !== option.dataset.value) {
      input.value = option.dataset.value;
      input.dispatchEvent(new Event("change", { bubbles: true }));
    }

    closeDropdown(dropdown);
  }

  document.addEventListener("click", function (event) {
    var dropdown = event.target.closest("[data-dropdown]");
    closeDropdowns(dropdown);

    if (!dropdown) {
      return;
    }

    var option = event.target.closest('[role="option"]');
    if (option) {
      selectOption(dropdown, option);
      dropdown.querySelector("[data-dropdown-trigger]").focus();

      return;
    }

    if (event.target.closest("[data-dropdown-trigger]")) {
      if (dropdown.querySelector("[data-dropdown-menu]").hidden) {
        openDropdown(dropdown);
      } else {
        closeDropdown(dropdown);
      }
    }
  });

  document.addEventListener("keydown", function (event) {
    var trigger = event.target.closest("[data-dropdown-trigger]");
    if (!trigger) {
      return;
    }

    var dropdown = trigger.closest("[data-dropdown]");
    var open = !dropdown.querySelector("[data-dropdown-menu]").hidden;
    var options = dropdownOptions(dropdown);
    var index = options.indexOf(dropdown.querySelector("[data-active]"));

    switch (event.key) {
      case "ArrowDown":
      case "ArrowUp":
        event.preventDefault();

        if (!open) {
          openDropdown(dropdown);

          return;
        }

        var step = event.key === "ArrowDown" ? 1 : -1;
        activateOption(dropdown, options[Math.min(Math.max(index + step, 0), options.length - 1)]);

        return;
      case "Home":
      case "End":
        if (open) {
          event.preventDefault();
          activateOption(dropdown, event.key === "Home" ? options[0] : options[options.length - 1]);
        }

        return;
      case "Enter":
      case " ":
        event.preventDefault();

        if (open && index >= 0) {
          selectOption(dropdown, options[index]);
        } else if (!open) {
          openDropdown(dropdown);
        }

        return;
      case "Escape":
        if (open) {
          event.preventDefault();
          closeDropdown(dropdown);
        }

        return;
      case "Tab":
        if (open) {
          closeDropdown(dropdown);
        }

        return;
    }
  });

  // Requests of elements with hx-confirm are confirmed in the dialog of the
  // page instead of the native confirm of the browser. The request is only
  // sent when the button that confirms submits the dialog; Escape, Cancel and
  // clicks on the backdrop drop it.
  var confirmDialog = document.querySelector("[data-confirm-dialog]");
  var pendingRequest = null;

  // showQuestion shows the question of a confirmation with its subject, such
  // as the name of the policy, highlighted. It is built from text, so that the
  // subject cannot add markup.
  function showQuestion(target, question, subject) {
    var at = subject ? question.indexOf(subject) : -1;

    if (at < 0) {
      target.textContent = question;

      return;
    }

    var highlight = document.createElement("strong");
    highlight.textContent = subject;

    target.replaceChildren(question.slice(0, at), highlight, question.slice(at + subject.length));
  }

  document.addEventListener("htmx:confirm", function (event) {
    if (!event.detail.question || !confirmDialog) {
      return;
    }

    event.preventDefault();

    var element = event.detail.elt;
    var accept = confirmDialog.querySelector("[data-confirm-accept]");

    confirmDialog.querySelector("[data-confirm-title]").textContent = element.dataset.confirmTitle || "Are you sure?";
    showQuestion(confirmDialog.querySelector("[data-confirm-message]"), event.detail.question, element.dataset.confirmSubject);
    accept.textContent = element.dataset.confirmLabel || "Confirm";
    accept.classList.toggle("button-danger", "confirmDanger" in element.dataset);

    pendingRequest = event.detail.issueRequest;
    confirmDialog.showModal();
  });

  if (confirmDialog) {
    confirmDialog.querySelector("form").addEventListener("submit", function (event) {
      var request = pendingRequest;
      pendingRequest = null;

      if (request && event.submitter && event.submitter.value === "confirm") {
        request(true);
      }
    });

    confirmDialog.addEventListener("cancel", function () {
      pendingRequest = null;
    });

    confirmDialog.addEventListener("click", function (event) {
      if (event.target === confirmDialog) {
        pendingRequest = null;
        confirmDialog.close("cancel");
      }
    });
  }

  // Rows of runs show their details below them when they are clicked. Links
  // and buttons in the details keep working.
  document.addEventListener("click", function (event) {
    var row = event.target.closest("[data-run-toggle]");
    if (!row || (event.target.closest("a") && !event.target.closest(".run-toggle"))) {
      return;
    }

    var detail = document.getElementById(row.dataset.runToggle);
    if (!detail) {
      return;
    }

    detail.hidden = !detail.hidden;
    row.setAttribute("aria-expanded", String(!detail.hidden));
  });

  // Tags that are not versions are hidden until they are shown. The choice is
  // kept while the server swaps in new content.
  var showHiddenTags = false;

  function syncHiddenTags() {
    document.querySelectorAll("[data-hidden-tags]").forEach(function (element) {
      element.toggleAttribute("data-show-hidden", showHiddenTags);
    });

    document.querySelectorAll("[data-toggle-hidden-tags]").forEach(function (button) {
      button.setAttribute("aria-pressed", String(showHiddenTags));
      button.querySelector("[data-show-label]").hidden = showHiddenTags;
      button.querySelector("[data-hide-label]").hidden = !showHiddenTags;
    });
  }

  document.addEventListener("click", function (event) {
    if (!event.target.closest("[data-toggle-hidden-tags]")) {
      return;
    }

    showHiddenTags = !showHiddenTags;
    syncHiddenTags();
  });

  // Inline code with a data-copy attribute is copied to the clipboard when
  // clicked and briefly shows a checkmark. The clipboard API is only
  // available in secure contexts and may be denied, such as in embedded
  // browsers, so fall back to copying a selected text area.
  function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text).catch(function () {
        return copySelection(text);
      });
    }

    return copySelection(text);
  }

  function copySelection(text) {
    return new Promise(function (resolve, reject) {
      var area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();

      var copied = false;
      try {
        copied = document.execCommand("copy");
      } catch (error) {
        copied = false;
      }

      document.body.removeChild(area);
      if (copied) {
        resolve();
      } else {
        reject(new Error("copy failed"));
      }
    });
  }

  // Buttons with a data-copy-url attribute copy a value that is not part of
  // the page, such as a masked secret, which is requested when clicked. The
  // clipboard is handed the pending value, as some browsers only allow
  // writing to it right after the click.
  function requestText(url) {
    return fetch(url, { method: "POST", credentials: "same-origin" }).then(function (response) {
      if (!response.ok) {
        throw new Error("request failed");
      }

      return response.text();
    });
  }

  function copyURL(url) {
    var text = requestText(url);
    if (window.ClipboardItem && navigator.clipboard && navigator.clipboard.write && window.isSecureContext) {
      var blob = text.then(function (value) {
        return new Blob([value], { type: "text/plain" });
      });

      return navigator.clipboard.write([new ClipboardItem({ "text/plain": blob })]).catch(function () {
        return text.then(copyText);
      });
    }

    return text.then(copyText);
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-copy], [data-copy-url]");
    if (!button) {
      return;
    }

    var copied = button.dataset.copyUrl ? copyURL(button.dataset.copyUrl) : copyText(button.dataset.copy);
    copied.then(function () {
      var status = button.querySelector("[data-copy-status]");
      if (status) {
        status.textContent = "Copied";
      }

      clearTimeout(button.copyTimeout);
      button.classList.add("copied");
      button.copyTimeout = setTimeout(function () {
        button.classList.remove("copied");
        if (status) {
          status.textContent = "";
        }
      }, 1500);
    }).catch(function () {});
  });

  // Pages with a streamed title, such as tasks, also use it for the document.
  function syncDocumentTitle() {
    var title = document.querySelector("[data-document-title]");
    if (title && title.textContent.trim()) {
      document.title = title.textContent.trim() + " · up";
    }
  }

  // Re-apply enhancements whenever the server swaps in new content.
  document.addEventListener("htmx:sseMessage", function () {
    syncDocumentTitle();
    setConnection("live");
    applyFilters();
    updateTimestamps();
    syncTabs();
    syncHiddenTags();
  });

  setInterval(updateTimestamps, 15000);
})();
