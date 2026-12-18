// Prints asset labels on a NIIMBOT D11 label printer via Web Bluetooth. The
// server renders each label as a black and white PNG; this script only sends
// it to the printer. The settings of labels, such as the contact lines, are
// personal, so they are stored in the browser. The protocol follows niimbluelib, the reverse engineered
// client of NIIMBOT printers: https://github.com/MultiMote/niimbluelib.
(function () {
  "use strict";

  var SERVICE = "e7810a71-73ae-499d-8c15-faa9aef0c3f2";

  // The printhead of the D11 is 96 dots wide, so each printed row is 12
  // bytes. Labels are rendered landscape and printed rotated by 90°.
  var PRINTHEAD = 96;
  // The D11 prints with a density from 1 to 3. Small text is only readable
  // when printed dark.
  var DENSITIES = [1, 2, 3];
  var DEFAULT_DENSITY = 3;
  // Labels are separated by gaps, which the printer feeds to.
  var LABEL_WITH_GAPS = 1;

  // The printer drops packets that are written too quickly.
  var PACKET_INTERVAL = 10;
  var TIMEOUT = 1000;
  var PAGE_TIMEOUT = 10000;
  var FINISH_TIMEOUT = 5000;
  var STATUS_INTERVAL = 300;
  // Connecting fails intermittently, in particular with BlueZ on Linux, so
  // it is retried like niimbluelib does.
  var CONNECT_ATTEMPTS = 3;
  var CONNECT_RETRY_DELAY = 500;

  var CMD = {
    printStart: 0x01,
    pageStart: 0x03,
    setPageSize: 0x13,
    printQuantity: 0x15,
    printClear: 0x20,
    setDensity: 0x21,
    setLabelType: 0x23,
    printBitmapRowIndexed: 0x83,
    printEmptyRow: 0x84,
    printBitmapRow: 0x85,
    printStatus: 0xa3,
    connect: 0xc1,
    pageEnd: 0xe3,
    printEnd: 0xf3,
  };

  // Responses that are not replies to a request.
  var NOT_SUPPORTED = 0x00;
  var PRINT_ERROR = 0xdb;
  var PAGE_INDEX = 0xe0;

  // A D11 that answers the connect request with this state uses the protocol
  // of the D110, which reports its progress only when it is polled.
  var CONNECTED_NEW = 2;

  var PRINT_ERRORS = {
    1: "the cover is open",
    2: "the printer is out of labels",
    3: "the battery is low",
    6: "the printer rejected the data",
    9: "the printer is busy",
  };

  // log writes what the driver does to the console, with the seconds since
  // the page loaded, to debug connections to the printer. It only logs once
  // window.DEBUG is set to true, such as in the console.
  function log() {
    if (window.DEBUG !== true) {
      return;
    }

    var args = Array.prototype.slice.call(arguments);
    args.unshift("[niimbot] " + (performance.now() / 1000).toFixed(3) + "s");
    console.log.apply(console, args);
  }

  function hex(bytes) {
    return Array.prototype.map
      .call(bytes, function (value) {
        return ("0" + value.toString(16)).slice(-2);
      })
      .join(" ");
  }

  // describe names an error, including the DOMException name of Web
  // Bluetooth, such as NetworkError.
  function describe(error) {
    return (error && error.name ? error.name + ": " : "") + (error && error.message);
  }

  function isRow(command) {
    return command === CMD.printBitmapRowIndexed || command === CMD.printEmptyRow || command === CMD.printBitmapRow;
  }

  function sleep(ms) {
    return new Promise(function (resolve) {
      setTimeout(resolve, ms);
    });
  }

  function u16(value) {
    return [(value >> 8) & 0xff, value & 0xff];
  }

  // packet frames a command as 55 55 <command> <length> <data> <checksum>
  // aa aa, where the checksum is the XOR of the command, the length and the
  // data. The connect request is prefixed with 03.
  function packet(command, data) {
    var bytes = [0x55, 0x55, command, data.length];
    var checksum = command ^ data.length;

    data.forEach(function (value) {
      bytes.push(value);
      checksum ^= value;
    });

    bytes.push(checksum, 0xaa, 0xaa);
    if (command === CMD.connect) {
      bytes.unshift(0x03);
    }

    return new Uint8Array(bytes);
  }

  // Printer is a connection to a printer that sends requests one at a time
  // and matches the responses by their command.
  function Printer(device) {
    this.device = device;
    this.characteristic = null;
    this.buffer = [];
    this.waiters = [];
    this.pageIndex = 0;
    this.onValue = this.receive.bind(this);
    this.device.addEventListener("gattserverdisconnected", this.disconnected.bind(this));
  }

  // disconnected fails the pending requests right away instead of letting
  // them time out, such as when the printer turns itself off.
  Printer.prototype.disconnected = function () {
    log("disconnected", { pending: this.waiters.length });
    this.characteristic = null;
    this.buffer = [];
    this.waiters.slice().forEach(function (waiter) {
      waiter.reject(new Error("the printer disconnected"));
    });
  };

  Printer.prototype.connect = async function () {
    for (var attempt = 1; ; attempt++) {
      var started = performance.now();
      log("connect attempt " + attempt + "/" + CONNECT_ATTEMPTS, {
        device: this.device.name,
        connected: this.device.gatt.connected,
      });

      try {
        await this.open();
        log("connected in " + Math.round(performance.now() - started) + "ms", { polled: this.polled });

        return;
      } catch (error) {
        log("connect attempt " + attempt + " failed after " + Math.round(performance.now() - started) + "ms: " + describe(error));
        this.disconnect();
        if (attempt >= CONNECT_ATTEMPTS) {
          throw error;
        }

        await sleep(CONNECT_RETRY_DELAY);
      }
    }
  };

  // open connects to the printer and negotiates the protocol. Data left over
  // from a previous connection is dropped, as it would be parsed as the
  // response.
  Printer.prototype.open = async function () {
    this.buffer = [];

    var server = await this.device.gatt.connect();
    log("GATT server connected");

    this.characteristic = await findCharacteristic(server);

    this.characteristic.addEventListener("characteristicvaluechanged", this.onValue);
    await this.characteristic.startNotifications();
    log("notifications started on " + this.characteristic.uuid);

    var state = await this.request(CMD.connect, [1], 0xc2, TIMEOUT);
    log("connect state " + state[0]);
    this.polled = state[0] === CONNECTED_NEW;
  };

  // The D11 also supports classic Bluetooth, which BlueZ may connect it over
  // instead of Bluetooth LE, so that it offers no services.
  var CLASSIC_BLUETOOTH =
    "the printer connected over classic Bluetooth instead of Bluetooth LE. On Linux, set " +
    "Experimental = true in /etc/bluetooth/main.conf, restart bluetooth and run: " +
    "bluetoothctl bearer <address of the printer> le";

  // findCharacteristic returns the characteristic that the printer is
  // controlled with.
  async function findCharacteristic(server) {
    var service;
    try {
      service = await server.getPrimaryService(SERVICE);
    } catch (error) {
      if (error.name === "NotFoundError") {
        throw new Error(CLASSIC_BLUETOOTH);
      }

      throw error;
    }

    var characteristics = await service.getCharacteristics();
    log(
      "characteristics",
      characteristics.map(function (c) {
        var flags = ["read", "write", "writeWithoutResponse", "notify", "indicate"].filter(function (flag) {
          return c.properties[flag];
        });

        return c.uuid + " " + flags.join(",");
      }),
    );

    var characteristic = characteristics.find(function (c) {
      return c.properties.notify && c.properties.writeWithoutResponse;
    });
    if (!characteristic) {
      throw new Error("the printer has no characteristic to print with");
    }

    return characteristic;
  }

  Printer.prototype.connected = function () {
    return this.characteristic !== null && this.device.gatt.connected;
  };

  Printer.prototype.disconnect = function () {
    if (this.characteristic) {
      this.characteristic.removeEventListener("characteristicvaluechanged", this.onValue);
      this.characteristic = null;
    }

    if (this.device.gatt.connected) {
      this.device.gatt.disconnect();
    }
  };

  // receive reassembles the packets of notifications, which may be split
  // over several notifications or carry several packets.
  Printer.prototype.receive = function (event) {
    var view = event.target.value;
    for (var i = 0; i < view.byteLength; i++) {
      this.buffer.push(view.getUint8(i));
    }

    while (this.buffer.length >= 2) {
      if (this.buffer[0] !== 0x55 || this.buffer[1] !== 0x55) {
        this.buffer = [];

        return;
      }

      if (this.buffer.length < 4) {
        return;
      }

      var size = this.buffer[3] + 7;
      if (this.buffer.length < size) {
        return;
      }

      var bytes = this.buffer.splice(0, size);
      this.dispatch(bytes[2], bytes.slice(4, size - 3));
    }
  };

  Printer.prototype.dispatch = function (command, data) {
    log("rx 0x" + hex([command]) + " [" + hex(data) + "]");

    if (command === PAGE_INDEX && data.length === 2) {
      this.pageIndex = (data[0] << 8) | data[1];
    }

    var error = null;
    if (command === PRINT_ERROR) {
      error = new Error(PRINT_ERRORS[data[0]] || "the printer reported error " + data[0]);
    } else if (command === NOT_SUPPORTED) {
      error = new Error("the printer does not support a request");
    }

    this.waiters.slice().forEach(function (waiter) {
      if (error) {
        waiter.reject(error);
      } else if (waiter.command === command) {
        waiter.resolve(data);
      }
    });
  };

  // expect resolves with the data of the next response with the command.
  Printer.prototype.expect = function (command, timeout) {
    var printer = this;

    return new Promise(function (resolve, reject) {
      var waiter = { command: command };
      var timer = setTimeout(function () {
        log("timed out after " + timeout + "ms waiting for 0x" + hex([command]));
        done();
        reject(new Error("the printer did not respond"));
      }, timeout);

      function done() {
        clearTimeout(timer);
        printer.waiters.splice(printer.waiters.indexOf(waiter), 1);
      }

      waiter.resolve = function (data) {
        done();
        resolve(data);
      };
      waiter.reject = function (error) {
        done();
        reject(error);
      };

      printer.waiters.push(waiter);
    });
  };

  Printer.prototype.write = async function (bytes) {
    var command = bytes[bytes[0] === 0x03 ? 3 : 2];
    if (!isRow(command)) {
      log("tx " + hex(bytes));
    }

    if (!this.characteristic) {
      throw new Error("the printer disconnected");
    }

    await sleep(PACKET_INTERVAL);
    await this.characteristic.writeValueWithoutResponse(bytes);
  };

  // request sends a command and resolves with the data of its response. The
  // response is expected before the request is sent, so that it is not
  // missed.
  Printer.prototype.request = async function (command, data, response, timeout) {
    var reply = this.expect(response, timeout);

    try {
      await this.write(packet(command, data));
    } catch (error) {
      reply.catch(function () {});
      throw error;
    }

    return reply;
  };

  // waitPrinted waits until the page was printed. The D11 reports it by
  // itself, the protocol of the D110 has to be polled.
  Printer.prototype.waitPrinted = async function () {
    var deadline = Date.now() + FINISH_TIMEOUT;

    while (Date.now() < deadline) {
      if (this.polled) {
        var status = await this.request(CMD.printStatus, [1], 0xb3, FINISH_TIMEOUT);
        if (status.length === 10 && status[2] !== 0) {
          throw new Error(PRINT_ERRORS[status[2]] || "the printer reported error " + status[2]);
        }

        if (status.length >= 2 && ((status[0] << 8) | status[1]) >= 1) {
          return;
        }
      } else if (this.pageIndex >= 1) {
        return;
      }

      await sleep(STATUS_INTERVAL);
    }

    throw new Error("the printer did not finish the label");
  };

  // print prints a single copy of a label, rendered landscape.
  Printer.prototype.print = async function (image, density) {
    var rows = encodeRows(image);
    var size = this.polled ? u16(image.width).concat(u16(PRINTHEAD)) : u16(image.width);

    this.pageIndex = 0;

    await this.request(CMD.setDensity, [density], 0x31, TIMEOUT);
    await this.request(CMD.setLabelType, [LABEL_WITH_GAPS], 0x33, TIMEOUT);
    await this.request(CMD.printStart, [1], 0x02, TIMEOUT);
    await this.request(CMD.printClear, [1], 0x30, PAGE_TIMEOUT);
    await this.request(CMD.pageStart, [1], 0x04, PAGE_TIMEOUT);
    await this.request(CMD.setPageSize, size, 0x14, PAGE_TIMEOUT);
    await this.request(CMD.printQuantity, u16(1), 0x16, PAGE_TIMEOUT);

    var started = performance.now();
    var bytes = 0;
    for (var i = 0; i < rows.length; i++) {
      bytes += rows[i].length;
      await this.write(rows[i]);
    }

    log("sent " + rows.length + " row packets, " + bytes + " bytes in " + Math.round(performance.now() - started) + "ms");

    await this.request(CMD.pageEnd, [1], 0xe4, PAGE_TIMEOUT);
    await this.waitPrinted();
    await this.request(CMD.printEnd, [1], 0xf4, TIMEOUT);
  };

  // encodeRows rotates the landscape image by 90° clockwise, so that each
  // column of the image is a row of the printhead, and encodes the rows as
  // packets. Identical consecutive rows are sent once with a repeat count.
  function encodeRows(image) {
    if (image.height !== PRINTHEAD) {
      throw new Error("the label must be " + PRINTHEAD + " pixels high");
    }

    var runs = [];
    for (var row = 0; row < image.width; row++) {
      var bytes = new Array(PRINTHEAD / 8).fill(0);
      var black = [];

      for (var col = 0; col < PRINTHEAD; col++) {
        var i = ((image.height - 1 - col) * image.width + row) * 4;
        var luminance = (image.data[i] + image.data[i + 1] + image.data[i + 2]) / 3;
        if (image.data[i + 3] > 127 && luminance < 128) {
          bytes[col >> 3] |= 0x80 >> (col & 7);
          black.push(col);
        }
      }

      var last = runs[runs.length - 1];
      if (last && last.repeat < 255 && last.bytes.join() === bytes.join()) {
        last.repeat++;
      } else {
        runs.push({ row: row, bytes: bytes, black: black, repeat: 1 });
      }
    }

    return runs.map(encodeRun);
  }

  // popcount counts the black dots in each third of a row, which the printer
  // expects in front of the row.
  function popcount(bytes) {
    var counts = [0, 0, 0];
    var chunk = bytes.length / 3;

    bytes.forEach(function (value, i) {
      for (; value; value &= value - 1) {
        counts[Math.floor(i / chunk)]++;
      }
    });

    return counts;
  }

  function encodeRun(run) {
    var header = u16(run.row);

    if (run.black.length === 0) {
      return packet(CMD.printEmptyRow, header.concat([run.repeat]));
    }

    header = header.concat(popcount(run.bytes), [run.repeat]);

    // Rows with few black dots are sent as the indexes of the dots.
    if (run.black.length <= 6) {
      var indexes = [];
      run.black.forEach(function (col) {
        indexes = indexes.concat(u16(col));
      });

      return packet(CMD.printBitmapRowIndexed, header.concat(indexes));
    }

    return packet(CMD.printBitmapRow, header.concat(run.bytes));
  }

  var SETTINGS_KEY = "up.labels";

  // loadSettings returns the stored settings, or the defaults if there are
  // none or the browser blocks the storage.
  function loadSettings() {
    var settings = { contact: [], density: DEFAULT_DENSITY };

    try {
      var stored = JSON.parse(localStorage.getItem(SETTINGS_KEY) || "{}");
      if (Array.isArray(stored.contact)) {
        settings.contact = stored.contact.filter(function (line) {
          return typeof line === "string" && line.trim() !== "";
        });
      }

      if (DENSITIES.indexOf(stored.density) !== -1) {
        settings.density = stored.density;
      }
    } catch (error) {
      // The defaults are used.
    }

    return settings;
  }

  // fetchLabel renders a label with the contact lines of the settings, which
  // are posted to not be part of the URL.
  async function fetchLabel(url) {
    var body = new URLSearchParams();
    loadSettings().contact.forEach(function (line) {
      body.append("line", line);
    });

    var response = await fetch(url, { method: "POST", credentials: "same-origin", body: body });
    if (!response.ok) {
      throw new Error((await response.text()).trim() || "the label could not be rendered");
    }

    return response.blob();
  }

  async function loadImage(url) {
    var bitmap = await createImageBitmap(await fetchLabel(url));
    var canvas = document.createElement("canvas");
    canvas.width = bitmap.width;
    canvas.height = bitmap.height;

    var context = canvas.getContext("2d");
    context.drawImage(bitmap, 0, 0);

    return context.getImageData(0, 0, canvas.width, canvas.height);
  }

  // The printer stays connected between labels and is reconnected after
  // failures, so that the browser only asks to choose it once.
  var printer = null;
  var printing = false;

  async function connectPrinter() {
    if (printer && printer.connected()) {
      return printer;
    }

    if (!printer) {
      var device = await navigator.bluetooth.requestDevice({
        filters: [{ namePrefix: "D11" }, { services: [SERVICE] }],
        optionalServices: [SERVICE],
      });
      log("chose device", { name: device.name, id: device.id });
      printer = new Printer(device);
    }

    await printer.connect();

    return printer;
  }

  // printLabel chooses the printer first, as browsers only show the chooser
  // right after a click.
  async function printLabel(url, setStatus) {
    printing = true;

    try {
      setStatus("Connecting…");
      var connected = await connectPrinter();
      var image = await loadImage(url);

      setStatus("Printing…");
      await connected.print(image, loadSettings().density);
    } catch (error) {
      // A failed job may leave the printer in an unknown state, so the next
      // label reconnects.
      if (printer) {
        printer.disconnect();
      }

      throw error;
    } finally {
      printing = false;
      releaseIfHidden();
    }
  }

  // Chrome and Edge support Web Bluetooth, but on Linux only with the flag
  // below.
  var UNSUPPORTED =
    "Printing requires Web Bluetooth. Use Chrome or Edge; on Linux, enable " +
    "chrome://flags/#enable-experimental-web-platform-features.";

  // Buttons are swapped in by the server, so they are disabled whenever the
  // browser cannot print.
  function syncButtons() {
    if (navigator.bluetooth) {
      return;
    }

    document.querySelectorAll("[data-print-label]").forEach(function (button) {
      button.disabled = true;
      button.title = UNSUPPORTED;
    });
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-print-label]");
    if (!button || button.disabled) {
      return;
    }

    var status = button.querySelector("[data-print-status]");
    var label = status.textContent;
    var setStatus = function (text) {
      status.textContent = text;
    };

    button.disabled = true;
    clearTimeout(button.printTimeout);

    printLabel(button.dataset.printLabel, setStatus)
      .then(function () {
        setStatus("Printed");
      })
      .catch(function (error) {
        // Closing the chooser of the browser is not an error.
        if (error.name === "NotFoundError") {
          setStatus(label);

          return;
        }

        console.error("Failed to print label", error);
        setStatus("Failed: " + error.message);
      })
      .finally(function () {
        button.disabled = false;
        button.printTimeout = setTimeout(function () {
          setStatus(label);
        }, 4000);
      });
  });

  // The server previews labels without the contact lines, which are only
  // known to the browser, so previews are replaced once they are rendered
  // with them. They are kept, as the server swaps in the preview again.
  var previews = {};

  function syncPreviews() {
    var contact = loadSettings().contact;
    if (contact.length === 0) {
      return;
    }

    document.querySelectorAll("img[data-label-preview]").forEach(function (img) {
      var key = img.dataset.labelPreview + "\n" + contact.join("\n");
      if (!previews[key]) {
        previews[key] = fetchLabel(img.dataset.labelPreview).then(function (blob) {
          return URL.createObjectURL(blob);
        });
        previews[key].catch(function () {
          delete previews[key];
        });
      }

      previews[key]
        .then(function (src) {
          if (img.src !== src) {
            img.src = src;
          }
        })
        .catch(function () {});
    });
  }

  function syncSettings() {
    document.querySelectorAll("[data-label-settings]:not([data-loaded])").forEach(function (form) {
      var settings = loadSettings();
      form.elements.contact.value = settings.contact.join("\n");
      form.elements.density.value = String(settings.density);
      form.dataset.loaded = "";
    });
  }

  document.addEventListener("submit", function (event) {
    var form = event.target.closest("[data-label-settings]");
    if (!form) {
      return;
    }

    event.preventDefault();

    var status = form.querySelector("[data-settings-status]");
    var settings = {
      contact: form.elements.contact.value
        .split("\n")
        .map(function (line) {
          return line.trim();
        })
        .filter(Boolean),
      density: Number(form.elements.density.value),
    };

    try {
      localStorage.setItem(SETTINGS_KEY, JSON.stringify(settings));
      status.textContent = "Saved";
    } catch (error) {
      status.textContent = "Not saved, as this browser blocks storing settings.";
    }
  });

  // Clicking a label magnifies it in a dialog. The dialog is not part of the
  // content that the server swaps in, so that updates do not close it.
  var dialog = null;

  function labelDialog() {
    if (!dialog) {
      dialog = document.createElement("dialog");
      dialog.className = "label-dialog";
      dialog.setAttribute("aria-label", "Asset label");
      dialog.appendChild(document.createElement("img"));
      dialog.addEventListener("click", function () {
        dialog.close();
      });
      document.body.appendChild(dialog);
    }

    return dialog;
  }

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-label-zoom]");
    if (!button) {
      return;
    }

    var preview = button.querySelector("img");
    var magnified = labelDialog();
    var img = magnified.querySelector("img");
    img.src = preview.src;
    img.alt = preview.alt;
    magnified.showModal();
  });

  function sync() {
    syncButtons();
    syncPreviews();
    syncSettings();
  }

  // The printer only accepts one connection, so it is released when the page
  // is hidden, once the label is printed, so that other tabs can print.
  function releaseIfHidden() {
    if (document.hidden && !printing && printer && printer.connected()) {
      log("releasing the printer, as the page is hidden");
      printer.disconnect();
    }
  }

  document.addEventListener("visibilitychange", releaseIfHidden);

  window.addEventListener("pagehide", function () {
    if (printer) {
      printer.disconnect();
    }
  });

  document.addEventListener("htmx:sseMessage", sync);
  sync();
})();
