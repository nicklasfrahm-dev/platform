// Behaviour of the editor: slugs follow the title of new posts until they
// are edited, Ctrl+S or Cmd+S saves, destructive forms ask for confirmation
// and leaving a page with unsaved changes asks first.
(function () {
  "use strict";

  // Mirrors content.Slugify.
  function slugify(title) {
    return title
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "")
      .slice(0, 80)
      .replace(/-+$/, "");
  }

  var title = document.querySelector("input[name=title]");
  var slug = document.querySelector("input[name=slug][data-follow-title]");
  if (title && slug) {
    var edited = slug.value !== "" && slug.value !== slugify(title.value);
    slug.addEventListener("input", function () {
      edited = slug.value !== "";
    });
    title.addEventListener("input", function () {
      if (!edited) {
        slug.value = slugify(title.value);
      }
    });
  }

  var dirty = false;
  var editor = document.querySelector("form[data-editor]");
  if (editor) {
    editor.addEventListener("input", function () {
      dirty = true;
    });
    editor.addEventListener("submit", function () {
      dirty = false;
    });
    window.addEventListener("beforeunload", function (event) {
      if (dirty) {
        event.preventDefault();
      }
    });
    document.addEventListener("keydown", function (event) {
      if ((event.ctrlKey || event.metaKey) && event.key === "s") {
        event.preventDefault();
        editor.requestSubmit();
      }
    });
  }

  document.querySelectorAll("form[data-confirm]").forEach(function (form) {
    form.addEventListener("submit", function (event) {
      if (!window.confirm(form.getAttribute("data-confirm"))) {
        event.preventDefault();
        return;
      }
      dirty = false;
    });
  });
})();
