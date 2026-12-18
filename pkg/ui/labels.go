package ui

import (
	"bytes"
	"errors"
	"image/png"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/label"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

// maxLabelForm limits the contact lines posted for a label.
const maxLabelForm = 4 << 10

// machineLabel renders the asset label of a machine as a black and white PNG,
// which the browser prints on a NIIMBOT label printer via Web Bluetooth. The
// contact lines, which the browser stores in its settings, are posted as
// "line" values, so that they are not part of the URL.
func (r *Router) machineLabel(writer http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(writer, req.Body, maxLabelForm)

	err := req.ParseForm()
	if err != nil {
		http.Error(writer, err.Error(), http.StatusBadRequest)

		return
	}

	item, err := r.machines.Get(req.Context(), req.PathValue("name"))
	if errors.Is(err, machine.ErrNotFound) {
		http.NotFound(writer, req)

		return
	}

	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to get machine", slog.Any("error", err))
		http.Error(writer, err.Error(), http.StatusInternalServerError)

		return
	}

	img, err := label.Render(newMachineLabel(item, baseURL(req), contactLines(req.PostForm["line"])))
	if err != nil {
		r.logger.WarnContext(req.Context(), "Failed to render label", slog.Any("error", err))
		http.Error(writer, err.Error(), http.StatusUnprocessableEntity)

		return
	}

	var buf bytes.Buffer

	err = png.Encode(&buf, img)
	if err != nil {
		http.Error(writer, err.Error(), http.StatusInternalServerError)

		return
	}

	writer.Header().Set("Content-Type", "image/png")
	writer.Header().Set("Cache-Control", "no-cache")
	_, _ = writer.Write(buf.Bytes())
}

// newMachineLabel links the label to the page of the machine and lists its
// name, the MAC address of its first interface and the contact lines.
func newMachineLabel(item machine.Machine, base string, contact []string) label.Label {
	lines := []string{item.Metadata.Name}
	if len(item.Spec.Interfaces) > 0 && item.Spec.Interfaces[0].MAC != "" {
		lines = append(lines, item.Spec.Interfaces[0].MAC)
	}

	return label.Label{
		URL:   base + string(components.MachineURL(item.Metadata.Name)),
		Lines: append(lines, contact...),
	}
}

// contactLines drops the empty lines of the contact.
func contactLines(lines []string) []string {
	contact := make([]string, 0, len(lines))

	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			contact = append(contact, line)
		}
	}

	return contact
}
