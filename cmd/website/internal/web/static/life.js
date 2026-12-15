// Conway's Game of Life on a pixel grid behind pages outside of a session,
// as on the Dex sign in pages (charts/dex/files/web/templates/header.html).
// Cells fade in and out instead of blinking, the board wraps at its edges,
// and a fresh glider drops in every few generations so it never settles into
// a dead or frozen state. Moving the pointer sprinkles live cells; clicking
// launches a glider from where you clicked. The cells take the color of the
// --life token, so the board follows the color scheme.
//
// Copied from up (pkg/ui/static/life.js), but calmer: it runs behind every
// page of the website instead of a sign in card, so it is slower, sparser and
// fainter.
(function () {
  "use strict";

  var canvas = document.querySelector("canvas.life");
  if (!canvas) {
    return;
  }

  var ctx = canvas.getContext("2d");

  var CELL = 14; // grid pitch, in CSS px
  var GAP = 2; // space between cells, for the pixel look
  var TICK = 320; // ms per generation
  var FADE = 0.06; // per-frame easing of a cell toward alive/dead
  var SEED_DENSITY = 0.08;
  var GLIDER_EVERY = 25; // generations between spontaneous gliders
  var LIVE_ALPHA = 0.06;
  var GRID_ALPHA = 0.015;
  var LEVELS = 8; // fade levels, batched so fill style changes rarely

  // The classic glider, as [x, y] offsets inside a 3x3 box.
  var GLIDER = [[1, 0], [2, 1], [0, 2], [1, 2], [2, 2]];

  var reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  var dpr = 1;
  var cols = 0;
  var rows = 0;
  var cells = new Uint8Array(0);
  var next = new Uint8Array(0);
  var alpha = new Float32Array(0);
  var generation = 0;
  var lastTick = 0;
  var rgb = "255, 255, 255";

  function readColor() {
    rgb = getComputedStyle(document.documentElement).getPropertyValue("--life").trim() || rgb;
  }

  // Index of cell (i, j), wrapping around the edges of the board.
  function idx(i, j) {
    return (((j % rows) + rows) % rows) * cols + (((i % cols) + cols) % cols);
  }

  function resize() {
    dpr = Math.min(window.devicePixelRatio || 1, 2);
    var width = window.innerWidth;
    var height = window.innerHeight;
    canvas.width = Math.round(width * dpr);
    canvas.height = Math.round(height * dpr);
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    cols = Math.ceil(width / CELL);
    rows = Math.ceil(height / CELL);
    cells = new Uint8Array(cols * rows);
    next = new Uint8Array(cols * rows);
    alpha = new Float32Array(cols * rows);
    for (var k = 0; k < cells.length; k++) {
      cells[k] = Math.random() < SEED_DENSITY ? 1 : 0;
      alpha[k] = cells[k];
    }
  }

  function spawnGlider(ci, cj) {
    // Mirror at random so gliders head off in all four diagonals.
    var fx = Math.random() < 0.5 ? 1 : -1;
    var fy = Math.random() < 0.5 ? 1 : -1;
    GLIDER.forEach(function (offset) {
      cells[idx(ci + fx * (offset[0] - 1), cj + fy * (offset[1] - 1))] = 1;
    });
  }

  function step() {
    for (var j = 0; j < rows; j++) {
      for (var i = 0; i < cols; i++) {
        var n = 0;
        for (var dy = -1; dy <= 1; dy++) {
          for (var dx = -1; dx <= 1; dx++) {
            if (dx !== 0 || dy !== 0) {
              n += cells[idx(i + dx, j + dy)];
            }
          }
        }
        var k = j * cols + i;
        next[k] = n === 3 || (cells[k] === 1 && n === 2) ? 1 : 0;
      }
    }

    var swap = cells;
    cells = next;
    next = swap;

    generation++;
    if (generation % GLIDER_EVERY === 0) {
      spawnGlider(Math.floor(Math.random() * cols), Math.floor(Math.random() * rows));
    }
  }

  function draw() {
    ctx.clearRect(0, 0, canvas.width / dpr, canvas.height / dpr);
    var size = CELL - GAP;

    // A faint dot matrix under every cell, so the board reads as pixels even
    // where nothing is alive.
    var grid = new Path2D();
    var levels = [];
    for (var l = 0; l < LEVELS; l++) {
      levels.push(new Path2D());
    }
    for (var j = 0; j < rows; j++) {
      for (var i = 0; i < cols; i++) {
        var x = i * CELL;
        var y = j * CELL;
        grid.rect(x, y, size, size);
        var a = alpha[j * cols + i];
        if (a > 0.02) {
          levels[Math.min(LEVELS - 1, Math.floor(a * LEVELS))].rect(x, y, size, size);
        }
      }
    }
    ctx.fillStyle = "rgba(" + rgb + ", " + GRID_ALPHA + ")";
    ctx.fill(grid);
    for (var m = 0; m < LEVELS; m++) {
      ctx.fillStyle = "rgba(" + rgb + ", " + (LIVE_ALPHA * (m + 1)) / LEVELS + ")";
      ctx.fill(levels[m]);
    }
  }

  function frame(now) {
    if (!reduceMotion && now - lastTick >= TICK) {
      step();
      lastTick = now;
    }
    for (var k = 0; k < alpha.length; k++) {
      alpha[k] = reduceMotion ? cells[k] : alpha[k] + (cells[k] - alpha[k]) * FADE;
    }
    draw();
    requestAnimationFrame(frame);
  }

  if (!reduceMotion) {
    window.addEventListener("pointermove", function (event) {
      var i = Math.floor(event.clientX / CELL);
      var j = Math.floor(event.clientY / CELL);
      for (var n = 0; n < 1; n++) {
        cells[idx(i + Math.floor(Math.random() * 3) - 1, j + Math.floor(Math.random() * 3) - 1)] = 1;
      }
    });
    window.addEventListener("pointerdown", function (event) {
      spawnGlider(Math.floor(event.clientX / CELL), Math.floor(event.clientY / CELL));
    });
  }

  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", readColor);
  window.addEventListener("resize", resize);
  readColor();
  resize();
  requestAnimationFrame(frame);
})();
