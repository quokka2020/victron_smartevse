package smartevse

import (
	"testing"
	"time"

	"victron_smartevse/victron"

	"github.com/stretchr/testify/assert"
)

func newChargedTestEV(t *testing.T) (*SmartEVSE, *fakeDBusConn, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	evse, _, fakeConn, _ := newS2TestEV(t, func(ev *SmartEVSE) {
		ev.mode = "Smart"
		ev.activeStrategyMode = "Smart"
		ev.s2.now = func() time.Time { return now }
	})
	return evse, fakeConn, &now
}

func statusOf(t *testing.T, fakeConn *fakeDBusConn) victron.EV_Status {
	t.Helper()
	return victron.EV_Status(requirePathValue[int32](t, "/Status", fakeConn))
}

func TestFullCarIsReportedChargedAfterIdleTimeout(t *testing.T) {
	evse, fakeConn, now := newChargedTestEV(t)

	evse.mqttReceived("SmartEVSE/State", "Charging")
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "100")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))

	// car is full: current drops to zero
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	*now = now.Add(chargedIdleAfter - time.Second)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn), "short pauses stay Charging")

	// any periodic measurement picks up the timeout
	*now = now.Add(2 * time.Second)
	evse.mqttReceived("SmartEVSE/ESPTemp", "40")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))

	// car starts drawing again (e.g. after driving or heating)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "60")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))
}

func TestChargedIdleTrackingResetsOnUnplugAndStateChange(t *testing.T) {
	evse, fakeConn, now := newChargedTestEV(t)

	evse.mqttReceived("SmartEVSE/State", "Charging")
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	*now = now.Add(chargedIdleAfter)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))

	evse.mqttReceived("SmartEVSE/EVPlugState", "Disconnected")
	assert.Equal(t, victron.EV_Status_Disconnected, statusOf(t, fakeConn))

	// new session (Auto: paused until the CEM starts it): the idle period starts over
	evse.mqttReceived("SmartEVSE/EVPlugState", "Connected")
	evse.s2ControlCallback(victron.S2ChargeCommand{Charge: true, CurrentA: 10})
	evse.mqttReceived("SmartEVSE/Mode", "Smart")
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	evse.mqttReceived("SmartEVSE/State", "Charging")
	*now = now.Add(time.Minute)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))
	*now = now.Add(chargedIdleAfter)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))
}

// Sequence from a real log: current is offered, the car stays in B, the
// SmartEVSE tries to wake it ("Activate") and the car still declines.
func TestCarDecliningAfterActivationIsReportedCharged(t *testing.T) {
	evse, fakeConn, _ := newChargedTestEV(t)

	evse.mqttReceived("SmartEVSE/State", "Charging Stopped")
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	evse.mqttReceived("SmartEVSE/State", "Activate")
	assert.Equal(t, victron.EV_Status_Connected, statusOf(t, fakeConn))

	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))

	// a further wake-up attempt does not flicker the status
	evse.mqttReceived("SmartEVSE/State", "Activate")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))

	// the wake-up worked after all
	evse.mqttReceived("SmartEVSE/State", "Activate")
	evse.mqttReceived("SmartEVSE/State", "Charging")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))
}

// Sequence from a real log: the car briefly accepts charge and then ends the
// session itself (C -> B) because it is full.
func TestCarEndingChargeItselfIsReportedCharged(t *testing.T) {
	evse, fakeConn, _ := newChargedTestEV(t)

	evse.mqttReceived("SmartEVSE/State", "Charging Stopped")
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	assert.Equal(t, victron.EV_Status_Connected, statusOf(t, fakeConn), "resuming via Charging Stopped is not 'charged'")

	evse.mqttReceived("SmartEVSE/State", "Charging")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))

	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	assert.Equal(t, victron.EV_Status_Charged, statusOf(t, fakeConn))

	// car wants energy again
	evse.mqttReceived("SmartEVSE/State", "Charging")
	assert.Equal(t, victron.EV_Status_Charging, statusOf(t, fakeConn))

	// SmartEVSE stops (e.g. S2 Standby): not "charged"
	evse.mqttReceived("SmartEVSE/State", "Charging Stopped")
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	assert.Equal(t, victron.EV_Status_Connected, statusOf(t, fakeConn))

	// unplug clears it
	evse.mqttReceived("SmartEVSE/State", "Charging")
	evse.mqttReceived("SmartEVSE/State", "Connected to EV")
	evse.mqttReceived("SmartEVSE/EVPlugState", "Disconnected")
	assert.Equal(t, victron.EV_Status_Disconnected, statusOf(t, fakeConn))
	assert.False(t, evse.carDeclined)
}

func TestPausedChargerIsNeverReportedCharged(t *testing.T) {
	evse, fakeConn, now := newChargedTestEV(t)

	evse.mqttReceived("SmartEVSE/State", "Charging")
	evse.mqttReceived("SmartEVSE/Mode", "Pause")
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	*now = now.Add(2 * chargedIdleAfter)
	evse.mqttReceived("SmartEVSE/EVCurrentL1", "0")
	assert.Equal(t, victron.EV_Status_Waiting_for_start, statusOf(t, fakeConn))
}
