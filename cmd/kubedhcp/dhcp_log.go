package main

import (
	"strings"

	"github.com/sirupsen/logrus"
)

// dhcpComponents lists the message prefixes CoreDHCP hardcodes into its own
// log lines (e.g. "DHCPv4: loading plugin `metal`"). dhcpComponentHook
// turns each into a structured "component" field instead, so JSON
// consumers get a real field rather than having to string-parse the
// message.
//
//nolint:gochecknoglobals // static lookup table, not mutated after init
var dhcpComponents = []string{"DHCPv4", "DHCPv6"}

// dhcpComponentHook implements logrus.Hook.
type dhcpComponentHook struct{}

// Levels implements logrus.Hook: this hook applies at every level.
func (dhcpComponentHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

// Fire implements logrus.Hook.
func (dhcpComponentHook) Fire(entry *logrus.Entry) error {
	for _, component := range dhcpComponents {
		prefix := component + ": "

		if strings.HasPrefix(entry.Message, prefix) {
			entry.Data["component"] = component
			entry.Message = strings.TrimPrefix(entry.Message, prefix)

			break
		}
	}

	entry.Message = capitalizeFirst(entry.Message)

	return nil
}
