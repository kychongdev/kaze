package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUpgradeGate(t *testing.T) {
	t.Parallel()

	var gate upgradeGate

	// A running command keeps an upgrade out.
	assert.True(t, gate.beginCommand())
	assert.Contains(t, gate.beginUpgrade(), "Compose command is running")

	gate.endCommand()

	// A running upgrade keeps commands and other upgrades out.
	assert.Empty(t, gate.beginUpgrade())
	assert.False(t, gate.beginCommand())
	assert.Contains(t, gate.beginUpgrade(), "upgrading already")

	gate.endUpgrade()
	assert.True(t, gate.beginCommand())
}
