// Client-side conveniences for the API reference. The pages are rendered by
// the server and work without this script, which switches tabs, such as the
// language of request samples, and copies code.
(function () {
  "use strict";

  // The language of request samples is remembered across pages.
  var storageKey = "up.docs.language";

  function load(key) {
    try {
      return window.localStorage.getItem(key);
    } catch (err) {
      return null;
    }
  }

  function store(key, value) {
    try {
      window.localStorage.setItem(key, value);
    } catch (err) {
      // Storage may be disabled, then the choice lasts for the page.
    }
  }

  // The card or section that holds a tab bar and its panels.
  function tabset(tabs) {
    return tabs.closest("[data-docs-tabset]") || tabs.parentElement;
  }

  // Activates the tab with the given ID and shows its panel, if the tab
  // bar has a tab with that ID.
  function select(tabs, id) {
    var buttons = tabs.querySelectorAll("[data-docs-tab]");
    var found = Array.prototype.some.call(buttons, function (button) {
      return button.dataset.docsTab === id;
    });

    if (!found) {
      return;
    }

    buttons.forEach(function (button) {
      var active = button.dataset.docsTab === id;
      button.classList.toggle("active", active);
      button.setAttribute("aria-selected", String(active));
    });

    Array.prototype.forEach.call(tabset(tabs).children, function (panel) {
      if (panel.dataset.docsPanel !== undefined) {
        panel.hidden = panel.dataset.docsPanel !== id;
      }
    });
  }

  // Tab bars with the same sync key switch together.
  function selectSynced(sync, id) {
    document.querySelectorAll('[data-docs-tabs="' + sync + '"]').forEach(function (tabs) {
      select(tabs, id);
    });
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-docs-tab]");
    if (button) {
      var tabs = button.closest("[data-docs-tabs]");
      var sync = tabs.dataset.docsTabs;

      if (sync) {
        selectSynced(sync, button.dataset.docsTab);
        store(storageKey, button.dataset.docsTab);
      } else {
        select(tabs, button.dataset.docsTab);
      }

      return;
    }

    var copy = event.target.closest("[data-docs-copy]");
    if (copy) {
      var panel = tabset(copy).querySelector(".docs-tab-panel:not([hidden]) pre");
      if (!panel) {
        return;
      }

      navigator.clipboard.writeText(panel.textContent).then(function () {
        copy.classList.add("copied");
        setTimeout(function () {
          copy.classList.remove("copied");
        }, 1500);
      });
    }
  });

  var language = load(storageKey);
  if (language) {
    selectSynced("language", language);
  }

  // Copying needs the clipboard API, which is only available on secure
  // origins.
  if (navigator.clipboard) {
    document.querySelectorAll("[data-docs-copy]").forEach(function (copy) {
      copy.hidden = false;
    });
  }
})();
