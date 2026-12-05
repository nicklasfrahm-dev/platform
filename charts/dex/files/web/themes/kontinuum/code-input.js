// Per-character code fields (device user codes, one-time codes).
//
// Each field is one real <input> laid invisibly over a row of character
// cells, so typing, pasting, autofill and mobile keyboards behave like a
// single text field while each character shows in its own cell. Markup:
//
//   <div data-code-field data-code-length="8" data-code-group="4" data-code-charset="alnum">
//     <input ...>                              the real input, submitted as-is
//     <span data-cell></span> x length         one per character
//     <span data-code-dash></span>             optional, between the groups
//     <span data-code-caret class="hidden"></span>
//   </div>
//
// data-code-group splits the code into two groups joined by a dash after
// that many characters (0 or absent: no dash). data-code-charset is
// "alnum" (letters and digits, upper-cased) or "digits".
(() => {
    function setup(field) {
        const input = field.querySelector("input");
        const cells = field.querySelectorAll("[data-cell]");
        const dash = field.querySelector("[data-code-dash]");
        const caret = field.querySelector("[data-code-caret]");
        const length = cells.length;
        const group = parseInt(field.dataset.codeGroup || "0", 10);
        const strip = field.dataset.codeCharset === "digits" ? /[^0-9]/g : /[^A-Z0-9]/g;

        // normalize() caps the code at its length, so drop the markup's
        // maxlength (the cap without JS): the browser applies it to pasted
        // text before normalize() can strip spaces and dashes, which would
        // cut off the end of a code pasted as "abcd - efgh".
        input.removeAttribute("maxlength");

        function normalize(value) {
            const chars = value.toUpperCase().replace(strip, "").slice(0, length);
            return group > 0 && chars.length > group ? chars.slice(0, group) + "-" + chars.slice(group) : chars;
        }

        // Maps a position in the input's value to a cell index, skipping
        // the dash between the groups.
        function cellIndex(pos) {
            return group > 0 && pos > group ? pos - 1 : pos;
        }

        function render() {
            const chars = input.value.replace("-", "");
            const focused = document.activeElement === input;

            // Mirror the input's selection (e.g. Ctrl+A) onto the cells.
            const start = focused ? input.selectionStart : 0;
            const end = focused ? input.selectionEnd : 0;
            const selecting = end > start;
            cells.forEach((cell, i) => {
                cell.textContent = chars[i] || "";
                cell.dataset.selected = selecting && cellIndex(start) <= i && i < cellIndex(end);
            });
            if (dash) {
                dash.dataset.selected = selecting && start <= group && end >= group + 1;
            }

            // Draw a blinking caret in the next empty cell while focused.
            const showCaret = focused && !selecting && chars.length < length;
            caret.classList.toggle("hidden", !showCaret);
            if (showCaret) {
                cells[chars.length].appendChild(caret);
            }
        }

        function caretToEnd() {
            input.setSelectionRange(input.value.length, input.value.length);
        }

        input.addEventListener("input", () => {
            input.value = normalize(input.value);
            caretToEnd();
            render();
        });

        // The cells can only show typing and deleting at the end, so keep
        // the real caret there too.
        input.addEventListener("keydown", (e) => {
            if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) {
                e.preventDefault();
            }
        });
        input.addEventListener("click", caretToEnd);
        input.addEventListener("focus", () => {
            caretToEnd();
            render();
        });
        input.addEventListener("blur", render);
        input.addEventListener("select", render);
        document.addEventListener("selectionchange", render);

        input.value = normalize(input.value);
        render();
    }

    document.querySelectorAll("[data-code-field]").forEach(setup);
})();
