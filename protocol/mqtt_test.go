package protocol_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bemasher/rtlamr/protocol"
	"github.com/bemasher/rtlamr/scm"
)

func TestMQTTJsonString(t *testing.T) {
	msg := protocol.LogMessage{
		// 12:00:00.129 at UTC-5 must be published as UTC.
		Time:    time.Date(2026, 12, 10, 12, 0, 0, 129_000_000, time.FixedZone("EST", -5*3600)),
		Message: scm.SCM{ID: 75392907, Consumption: 1234},
	}

	payload, err := msg.MQTTJsonString()
	if err != nil {
		t.Fatal(err)
	}

	var got map[string]string
	if err := json.Unmarshal([]byte(payload), &got); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"user_id":      "",
		"device_id":    "geo_external_sensor",
		"reading_time": "2026-12-10T17:00:00.12Z",
		"sensor_id":    "75392907",
		"consumption":  "1234",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}
