package router

import (
	"strings"
	"testing"
)

// Vectors taken from the router's own login form and the published client.
func TestArcMD5(t *testing.T) {
	const want = "edbd881f1ee2f76ba0bd70fd184f87711be991a0401fd07ccd4b199665f00761afc91731d8d8ba6cbb188b2ed5bfb465b9f3d30231eb0430b9f90fe91d136648"
	if got := arcMD5("admin"); got != want {
		t.Fatalf("arcMD5(admin) = %s, want %s", got, want)
	}
}

func TestLuciPassword(t *testing.T) {
	got := luciPassword("hunter2", "0123456789abcdef0123456789abcdef")
	if len(got) != 128 {
		t.Fatalf("expected 128 hex chars, got %d", len(got))
	}
	if got == luciPassword("hunter2", "ffffffffffffffffffffffffffffffff") {
		t.Fatal("password hash must depend on the login token")
	}
}

const owlFixture = `addROD("known_device_list", {"known_devices":[
 {"mac":"AA:BB:CC:DD:EE:FF","ip":"192.168.1.50","hostname":"pixel","name":"Pixel ); {9}","mac_vendor":"Google","ui_type":"phone","time_first_seen":"1700000000","time_last_active":"1700003600","activity":"1"},
 {"mac":"11-22-33-44-55-66","ip":"192.168.1.60","hostname":"laptop","name":"MacBook","mac_vendor":"Apple","ui_type":"laptop","time_first_seen":"1700000000","time_last_active":"1700000000"}
]});
addROD("dump_toplogy_station_info", {"stations":[
 {"station_mac":"aa:bb:cc:dd:ee:ff","online":"1","station_ip":"192.168.1.50","connect_type":"5G","signal_strength":"-52","snr":"41","link_rate":"866 Mbps","last_connect":"1700003400"},
 {"station_mac":"11:22:33:44:55:66","online":"0","connect_type":"2.4G","signal_strength":"-70","snr":"20","link_rate":"72 Mbps"}
]});
addROD("something_else", {"a":1});
`

func TestParseOwl(t *testing.T) {
	devices, err := parseKnownDevices(owlFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 {
		t.Fatalf("devices = %d, want 2", len(devices))
	}
	if got := strOf(devices[0], "name"); got != "Pixel ); {9}" {
		t.Fatalf("name with braces mangled: %q", got)
	}

	stations, err := parseStations(owlFixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(stations) != 2 {
		t.Fatalf("stations = %d, want 2", len(stations))
	}
	if !boolOf(stations[0], "online") {
		t.Fatal("station 0 should be online")
	}
	if boolOf(stations[1], "online") {
		t.Fatal("station 1 should be offline")
	}
	if got := intOf(stations[0], "signal_strength"); got != -52 {
		t.Fatalf("signal = %d, want -52", got)
	}
	if got := strOf(stations[0], "station_ip"); got != "192.168.1.50" {
		t.Fatalf("station ip = %q, want 192.168.1.50", got)
	}
}

func TestExtractQuotedValue(t *testing.T) {
	src := `addROD("blob", "{\"stations\":[]}");`
	raw, ok := extractAddROD(src, "blob")
	if !ok {
		t.Fatal("not found")
	}
	if !strings.Contains(raw, `"stations"`) {
		t.Fatalf("unexpected value %q", raw)
	}
}

func TestNormalizeMAC(t *testing.T) {
	for _, in := range []string{"AA-BB-CC-DD-EE-FF", "aa:bb:cc:dd:ee:ff", " AA:BB:CC:DD:EE:FF "} {
		if got := normalizeMAC(in); got != "aa:bb:cc:dd:ee:ff" {
			t.Fatalf("normalizeMAC(%q) = %q", in, got)
		}
	}
}
