package config

import (
	"testing"
)

func FuzzUnmarshalConfigYAML(f *testing.F) {
	if sample, err := MarshalYAML(DefaultConfig()); err == nil {
		f.Add(sample)
	}
	f.Add([]byte(`client_name: "EXAMPLE"` + "\n" + `stream_name: "STREAM01"` + "\n"))
	f.Add([]byte(`a: &x [1, 2]` + "\n" + `b: *x` + "\n"))
	f.Add([]byte(`a: *dangling` + "\n"))
	f.Add([]byte(`{}`))
	f.Add([]byte{})

	f.Fuzz(func(_ *testing.T, data []byte) {
		var cfg Config
		if err := UnmarshalConfig(".yaml", data, &cfg); err == nil {
			cfg.ApplyDefaults()
			_ = cfg.Validate()
		}
		var cfgJSON Config
		if err := UnmarshalConfig(".json", data, &cfgJSON); err == nil {
			cfgJSON.ApplyDefaults()
			_ = cfgJSON.Validate()
		}
	})
}
