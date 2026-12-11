// Client-side conveniences for the API reference. The pages are rendered by
// the server and work without this script, which switches tabs, such as the
// language of request samples, copies code and sends the requests of Try it.
(function () {
  "use strict";

  // The language of request samples is remembered across pages.
  var languageKey = "up.docs.language";
  // The bearer token is only kept in the browser tab, as it grants access to
  // the API.
  var tokenKey = "up.docs.token";

  function load(storage, key) {
    try {
      return window[storage].getItem(key);
    } catch (err) {
      return null;
    }
  }

  function store(storage, key, value) {
    try {
      if (value) {
        window[storage].setItem(key, value);
      } else {
        window[storage].removeItem(key);
      }
    } catch (err) {
      // Storage may be disabled, then the value lasts for the page.
    }
  }

  // The token entered in the sidebar, which outlives the storage if it is
  // disabled.
  var token = load("sessionStorage", tokenKey) || "";

  // The card or section that holds a tab bar and its panels.
  function tabset(element) {
    return element.closest("[data-docs-tabset]") || element.parentElement;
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
  function selectSynced(root, sync, id) {
    root.querySelectorAll('[data-docs-tabs="' + sync + '"]').forEach(function (tabs) {
      select(tabs, id);
    });
  }

  // Describes how Try it authenticates its requests.
  function describeAuth() {
    var text = "Not signed in: enter a bearer token in the sidebar.";
    if (token) {
      text = "Sent with your bearer token.";
    } else if (document.body.dataset.docsSession === "true") {
      text = "Sent with your session.";
    }

    document.querySelectorAll("[data-docs-try-auth]").forEach(function (element) {
      element.textContent = text;
    });
  }

  // Enhances the page and content swapped into it, such as request samples
  // rendered for the values entered in Try it.
  function init(root) {
    var language = load("localStorage", languageKey);
    if (language) {
      selectSynced(root, "language", language);
    }

    // Copying needs the clipboard API, which is only available on secure
    // origins.
    if (navigator.clipboard) {
      root.querySelectorAll("[data-docs-copy]").forEach(function (copy) {
        copy.hidden = false;
      });
    }
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-docs-tab]");
    if (button) {
      var tabs = button.closest("[data-docs-tabs]");
      var sync = tabs.dataset.docsTabs;

      if (sync) {
        selectSynced(document, sync, button.dataset.docsTab);
        store("localStorage", languageKey, button.dataset.docsTab);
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

  document.addEventListener("input", function (event) {
    if (event.target.matches("[data-docs-token]")) {
      token = event.target.value.trim();
      store("sessionStorage", tokenKey, token);
      describeAuth();
    }
  });

  // The URL of a request, with the path and query parameters entered.
  function requestURL(form) {
    var query = new URLSearchParams();
    var path = form.dataset.path;

    form.querySelectorAll("[data-in]").forEach(function (input) {
      var value = input.value;
      if (input.dataset.in === "path") {
        path = path.split("{" + input.dataset.name + "}").join(encodeURIComponent(value));
      } else if (input.dataset.in === "query" && value !== "") {
        query.append(input.dataset.name, value);
      }
    });

    var search = query.toString();

    return search ? path + "?" + search : path;
  }

  // The headers of a request: the header parameters entered, the content
  // type of the body and the bearer token, if any.
  function requestHeaders(form) {
    var headers = new Headers();

    form.querySelectorAll('[data-in="header"]').forEach(function (input) {
      if (input.value !== "") {
        headers.set(input.dataset.name, input.value);
      }
    });

    if (form.dataset.contentType) {
      headers.set("Content-Type", form.dataset.contentType);
    }

    if (token) {
      headers.set("Authorization", "Bearer " + token);
    }

    return headers;
  }

  // Appends text to an element as tokens of highlighted JSON. Text nodes
  // are used, so that the response cannot inject markup.
  var jsonToken = /("(?:\\.|[^"\\])*")(\s*:)?|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)|\b(true|false|null)\b/g;

  function appendJSON(element, text) {
    var last = 0;
    var match;

    jsonToken.lastIndex = 0;

    while ((match = jsonToken.exec(text)) !== null) {
      element.appendChild(document.createTextNode(text.slice(last, match.index)));

      var span = document.createElement("span");
      if (match[1]) {
        span.className = match[2] ? "tok-key" : "tok-string";
        span.textContent = match[1];
        element.appendChild(span);
        if (match[2]) {
          element.appendChild(document.createTextNode(match[2]));
        }
      } else {
        span.className = match[3] ? "tok-number" : "tok-literal";
        span.textContent = match[0];
        element.appendChild(span);
      }

      last = jsonToken.lastIndex;
    }

    element.appendChild(document.createTextNode(text.slice(last)));
  }

  function showResponse(card, status, tone, meta, text, json) {
    var view = card.querySelector("[data-docs-response]");
    var badge = view.querySelector("[data-docs-response-status]");
    var body = view.querySelector("[data-docs-response-body]");

    badge.textContent = status;
    badge.className = "badge badge-" + tone;
    view.querySelector("[data-docs-response-meta]").textContent = meta;
    body.textContent = "";

    if (json) {
      appendJSON(body, text);
    } else {
      body.textContent = text;
    }

    view.hidden = false;
  }

  // Sends the request of a Try it form from the browser. Without a bearer
  // token, the session cookie of a signed in user authenticates it.
  function send(form) {
    if (!form.reportValidity()) {
      return;
    }

    var card = form.closest(".docs-card");
    var button = form.querySelector("[data-docs-send]");
    var init = {
      method: form.dataset.method,
      headers: requestHeaders(form),
      credentials: "same-origin",
    };

    var body = form.querySelector("[data-docs-body]");
    if (body) {
      init.body = body.value;
    }

    var started = performance.now();
    button.disabled = true;

    fetch(requestURL(form), init)
      .then(function (response) {
        return response.text().then(function (text) {
          var type = response.headers.get("Content-Type") || "";
          var json = type.indexOf("json") >= 0;

          if (json) {
            try {
              text = JSON.stringify(JSON.parse(text), null, 2);
            } catch (err) {
              json = false;
            }
          }

          var tone = response.ok ? "success" : "danger";
          var meta = Math.round(performance.now() - started) + " ms" + (type ? " · " + type.split(";")[0] : "");
          showResponse(card, response.status + " " + response.statusText, tone, meta, text, json);
        });
      })
      .catch(function (err) {
        showResponse(card, "Failed", "danger", "", String(err), false);
      })
      .finally(function () {
        button.disabled = false;
      });
  }

  document.addEventListener("submit", function (event) {
    if (event.target.matches("[data-docs-try]")) {
      event.preventDefault();
      send(event.target);
    }
  });

  // htmx loads the page and every swapped element, such as new request
  // samples.
  document.addEventListener("htmx:load", function (event) {
    init(event.detail.elt);
  });

  // The search palette finds operations and schemas. Its entries are
  // rendered by the server and filtered here.
  var palette = document.querySelector("[data-docs-palette]");

  function paletteResults() {
    return Array.prototype.slice.call(palette.querySelectorAll("[data-docs-result]"));
  }

  function visibleResults() {
    return paletteResults().filter(function (result) {
      return !result.parentElement.hidden;
    });
  }

  function activeResult() {
    return palette.querySelector("[data-docs-result].active");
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

  // Ranks schemas below every operation, as people mostly look for
  // endpoints. It exceeds the scores of the titles.
  var schemaPenalty = 3;

  // Shows the entries that contain every word of the query. Operations come
  // before schemas. Within each, entries whose title starts with the first
  // word come first, then the ones whose title contains it, each in the
  // order of the reference.
  function filter(query) {
    var terms = query.toLowerCase().split(/\s+/).filter(Boolean);
    var list = palette.querySelector("[data-docs-results]");

    var entries = paletteResults().map(function (result) {
      var title = result.dataset.title;
      var score = 2;

      if (terms.length === 0 || title.indexOf(terms[0]) === 0) {
        score = 0;
      } else if (title.indexOf(terms[0]) > 0) {
        score = 1;
      }

      if (result.dataset.kind === "schema") {
        score += schemaPenalty;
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
    palette.querySelector("[data-docs-results-empty]").hidden = visible.length > 0;
    activate(visible[0] || null);
  }

  function openPalette() {
    if (!palette || palette.open) {
      return;
    }

    var input = palette.querySelector("[data-docs-search]");
    palette.showModal();
    input.select();
    filter(input.value);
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
    paletteResults().forEach(function (result, index) {
      result.dataset.index = String(index);
    });

    // ⌘K is shown on Apple devices, Ctrl K elsewhere.
    var apple = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
    if (!apple) {
      document.querySelectorAll("[data-docs-shortcut]").forEach(function (kbd) {
        kbd.textContent = "Ctrl K";
      });
    }

    document.addEventListener("keydown", function (event) {
      var typing = /^(INPUT|TEXTAREA|SELECT)$/.test(event.target.tagName) || event.target.isContentEditable;

      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        if (palette.open) {
          palette.close();
        } else {
          openPalette();
        }
      } else if (event.key === "/" && !typing && !palette.open) {
        event.preventDefault();
        openPalette();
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
      if (event.target.matches("[data-docs-search]")) {
        filter(event.target.value);
      }
    });

    palette.addEventListener("mousemove", function (event) {
      var result = event.target.closest("[data-docs-result]");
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

    document.querySelectorAll("[data-docs-search-open]").forEach(function (button) {
      button.addEventListener("click", openPalette);
    });
  }

  document.querySelectorAll("[data-docs-token]").forEach(function (input) {
    input.value = token;
  });

  // Signing in returns to the current page.
  document.querySelectorAll("[data-docs-login]").forEach(function (link) {
    link.search = "?redirect=" + encodeURIComponent(location.pathname);
  });

  init(document);
  describeAuth();
})();
