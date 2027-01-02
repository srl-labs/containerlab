package schemas

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	clabtypes "github.com/srl-labs/containerlab/types"
)

func TestPortMappingPattern(t *testing.T) {
	b, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Items struct {
					Pattern string
				}
			}
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(
		schema.Definitions["node-config"].Properties["ports"].Items.Pattern,
	)
	for _, tc := range []struct {
		spec  string
		valid bool
	}{
		{spec: "80:8080", valid: true},
		{spec: "127.0.0.1:8022:22/tcp", valid: true},
		{spec: "55555:43555/udp", valid: true},
		{spec: "55555:43555/sctp", valid: true},
		{spec: "8022:22/ts", valid: true},
		{spec: " 8574:57400/TS ", valid: true},
		{spec: "9000-9001:80-81/ts", valid: true},
		{spec: "1:65535/ts", valid: true},
		{spec: "65535:1/ts", valid: true},
		{spec: "22/ts"},
		{spec: "0:22/ts"},
		{spec: "8022:0/ts"},
		{spec: "65536:22/ts"},
		{spec: "8022:65536/ts"},
		{spec: "127.0.0.1:8022:22/ts"},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			if got := pattern.MatchString(tc.spec); got != tc.valid {
				t.Errorf("schema accepts = %v, want %v", got, tc.valid)
			}
			if strings.HasSuffix(strings.ToLower(strings.TrimSpace(tc.spec)), "/ts") {
				_, _, err := clabtypes.SplitDockerAndTailscalePorts([]string{tc.spec})
				if (err == nil) != tc.valid {
					t.Errorf("runtime error = %v, schema expects valid = %v", err, tc.valid)
				}
			}
		})
	}
}

func TestNetemDurationPattern(t *testing.T) {
	b, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Pattern string
			}
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(schema.Definitions["netem"].Properties["delay"].Pattern)
	for _, tc := range []struct {
		duration string
		valid    bool
	}{
		{duration: "100ms", valid: true},
		{duration: "1.5s", valid: true},
		{duration: "1m30s", valid: true},
		{duration: "250µs", valid: true},
		{duration: "250us", valid: true},
		{duration: "100"},
		{duration: "-5ms"},
		{duration: "5 ms"},
	} {
		t.Run(tc.duration, func(t *testing.T) {
			if got := pattern.MatchString(tc.duration); got != tc.valid {
				t.Errorf("schema accepts = %v, want %v", got, tc.valid)
			}
			d, err := time.ParseDuration(tc.duration)
			if tc.valid && (err != nil || d < 0) {
				t.Errorf("the schema accepts %q, but the topology doesn't: %v", tc.duration, err)
			}
		})
	}
}

// A kind-specific key is rejected for every kind that does not support it, as the runtime does.
func TestL2TransparencyIsRejectedForOtherKinds(t *testing.T) {
	b, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Not struct {
				AnyOf []struct {
					Required []string
				}
			}
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}

	for name, def := range schema.Definitions {
		if !strings.HasPrefix(name, "kind-specific-config-") {
			continue
		}
		denied := false
		for _, rule := range def.Not.AnyOf {
			denied = denied || slices.Contains(rule.Required, "l2-transparency")
		}
		if want := name != "kind-specific-config-bridge"; denied != want {
			t.Errorf("%s denies l2-transparency = %v, want %v", name, denied, want)
		}
	}
}

// The linux startup-config-path key is carried by the linux kind alone, and every other kind
// denies it, as the runtime does.
func TestStartupConfigPathIsLinuxOnly(t *testing.T) {
	b, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Type string `json:"type"`
			}
			Not struct {
				AnyOf []struct {
					Required []string
				}
			}
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}

	if prop, ok := schema.Definitions["node-config"].Properties["startup-config-path"]; !ok ||
		prop.Type != "string" {
		t.Errorf("node-config startup-config-path = %+v (present %v), want a string property",
			prop, ok)
	}

	for name, def := range schema.Definitions {
		if !strings.HasPrefix(name, "kind-specific-config-") {
			continue
		}
		denied := false
		for _, rule := range def.Not.AnyOf {
			denied = denied || slices.Contains(rule.Required, "startup-config-path")
		}
		if want := name != "kind-specific-config-linux"; denied != want {
			t.Errorf("%s denies startup-config-path = %v, want %v", name, denied, want)
		}
	}
}

func TestTopology(t *testing.T) {
	want, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}

	got := Topology()
	if !bytes.Equal(got, want) {
		t.Fatal("Topology() differs from clab.schema.json")
	}
	if !json.Valid(got) {
		t.Fatal("Topology() is not valid JSON")
	}

	// The caller gets its own copy, a change to it doesn't reach the next caller
	got[0] = 'x'
	if !bytes.Equal(Topology(), want) {
		t.Fatal("changing the returned schema changed the embedded one")
	}
}

// The key-algorithm field is exposed for both the node certificate block and the
// global certificate authority settings, and the CA oneOf keeps it exclusive with
// an external CA, like key-size and validity-duration.
func TestCertificateKeyAlgorithm(t *testing.T) {
	b, err := os.ReadFile("clab.schema.json")
	if err != nil {
		t.Fatal(err)
	}

	var schema struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Enum []string
			}
			OneOf []struct {
				Required []string
				AnyOf    []struct {
					Required []string
				}
				Not struct {
					AnyOf []struct {
						Required []string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}

	for _, def := range []string{"certificate-config", "certificate-authority-config"} {
		got, ok := schema.Definitions[def].Properties["key-algorithm"]
		if !ok {
			t.Fatalf("%s does not define key-algorithm", def)
		}

		if want := []string{"rsa", "ecdsa"}; !slices.Equal(got.Enum, want) {
			t.Errorf("%s key-algorithm enum = %v, want %v", def, got.Enum, want)
		}
	}

	caDef := schema.Definitions["certificate-authority-config"]
	if len(caDef.OneOf) != 2 {
		t.Fatalf("certificate-authority-config has %d oneOf rules, want 2", len(caDef.OneOf))
	}

	// The external CA branch rejects the generation-only parameters.
	external := caDef.OneOf[0]
	if !slices.Equal(external.Required, []string{"cert", "key"}) {
		t.Errorf("oneOf[0] requires %v, want [cert key]", external.Required)
	}

	denied := map[string]bool{}
	for _, rule := range external.Not.AnyOf {
		for _, field := range rule.Required {
			denied[field] = true
		}
	}

	for _, field := range []string{"key-size", "validity-duration", "key-algorithm"} {
		if !denied[field] {
			t.Errorf("oneOf[0] allows %q, but it cannot be set with an external CA", field)
		}
	}

	// The generation branch accepts key-algorithm as the only parameter.
	generated := caDef.OneOf[1]
	allowed := map[string]bool{}
	for _, rule := range generated.AnyOf {
		for _, field := range rule.Required {
			allowed[field] = true
		}
	}

	for _, field := range []string{"key-size", "validity-duration", "key-algorithm"} {
		if !allowed[field] {
			t.Errorf("oneOf[1] does not accept %q as a CA parameter", field)
		}
	}
}
