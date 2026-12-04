package main

import "testing"

func TestParseCLIArgs(t *testing.T) {
	cfg, err := parseCLIArgs([]string{"./examples/sample.yaml"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.FilePath != "./examples/sample.yaml" || cfg.Port != 8080 || cfg.NoOpen {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	cfg, err = parseCLIArgs([]string{"-f", "./a.yaml", "-p", "9090", "--no-open"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.FilePath != "./a.yaml" || cfg.Port != 9090 || !cfg.PortExplicit || !cfg.NoOpen {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	cfg, err = parseCLIArgs([]string{"./b.yaml", "--port=0", "--no-open"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.FilePath != "./b.yaml" || cfg.Port != 0 || !cfg.PortExplicit || !cfg.NoOpen {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	if _, err := parseCLIArgs([]string{}); err == nil {
		t.Fatal("expected error when no file is provided")
	}
	if _, err := parseCLIArgs([]string{"-p", "99999", "a.yaml"}); err == nil {
		t.Fatal("expected error for invalid port")
	}
}
