package health

import "testing"

func TestRegistryKeepsRegistrationOrderAndSanitizesStatus(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("geoip_country", false, func() string { return "degraded" }); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("data_zipcodes", true, func() string { return "secret path" }); err != nil {
		t.Fatal(err)
	}
	results := registry.Results()
	if len(results) != 2 || results[0].Key != "geoip_country" || results[0].Status != "degraded" || results[0].Critical || results[1].Key != "data_zipcodes" || results[1].Status != "error" || !results[1].Critical {
		t.Fatalf("unexpected health results: %#v", results)
	}
}

func TestRegistryRejectsInvalidAndDuplicateKeys(t *testing.T) {
	registry := NewRegistry()
	check := func() string { return "ok" }
	if err := registry.Register("GeoIP", false, check); err == nil {
		t.Fatal("invalid key was accepted")
	}
	if err := registry.Register("geoip_country", false, check); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("geoip_country", true, check); err == nil {
		t.Fatal("duplicate key was accepted")
	}
}

func TestRegistryKeepsStatsRegistrationOrderAndClampsNegativeValues(t *testing.T) {
	registry := NewRegistry()
	if err := registry.RegisterStat("zipcodes_total", func() int64 { return 90210 }); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterStat("states_total", func() int64 { return -1 }); err != nil {
		t.Fatal(err)
	}
	stats := registry.Stats()
	if len(stats) != 2 || stats[0] != (StatResult{Key: "zipcodes_total", Value: 90210}) || stats[1] != (StatResult{Key: "states_total", Value: 0}) {
		t.Fatalf("unexpected registered stats: %#v", stats)
	}
	if err := registry.RegisterStat("zipcodes_total", func() int64 { return 0 }); err == nil {
		t.Fatal("duplicate statistic was accepted")
	}
	if err := registry.RegisterStat("Unsafe.Key", func() int64 { return 0 }); err == nil {
		t.Fatal("invalid statistic key was accepted")
	}
}
