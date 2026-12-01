package tuning

import (
	"strings"
	"testing"
)

func TestProfilesFollowMemory(t *testing.T) {
	for ram, want := range map[int]Profile{256: Tiny, 512: Tiny, 768: Tiny, 1024: Small, 3072: Small, 4096: Medium, 12288: Medium, 16384: Large, 131072: Large} {
		if got := Detect(Server{RAMMB: ram, CPUs: 2}); got != want {
			t.Errorf("%d MB: %s, want %s", ram, got, want)
		}
	}
}

func TestSettingsStayInsideTheMachine(t *testing.T) {
	// For every size, the memory the database may take must leave room for the
	// rest of the system, and nothing may be zero or negative.
	for _, ram := range []int{256, 384, 512, 768, 1024, 2048, 4096, 8192, 16384, 65536} {
		for _, cpus := range []int{1, 2, 4, 16} {
			s := Server{RAMMB: ram, CPUs: cpus}
			_, my := MariaDB(s)
			_, pg := Postgres(s)
			pool := mb(t, get(my, "innodb_buffer_pool_size"))
			shared := mb(t, get(pg, "shared_buffers"))
			if ram >= 512 && pool > ram/2 {
				t.Errorf("%d MB: buffer pool %d MB is more than half the RAM", ram, pool)
			}
			if ram >= 512 && shared > ram/2 {
				t.Errorf("%d MB: shared_buffers %d MB is more than half the RAM", ram, shared)
			}
			for _, set := range append(append([]Setting{}, my...), pg...) {
				if strings.HasPrefix(set.Value, "0") || strings.HasPrefix(set.Value, "-") {
					t.Errorf("%d MB/%d CPU: %s = %s", ram, cpus, set.Key, set.Value)
				}
			}
		}
	}
}

func TestTinyServersGetFrugalSettings(t *testing.T) {
	s := Server{RAMMB: 512, CPUs: 1}
	text, kv := MariaDB(s)
	if get(kv, "performance_schema") != "OFF" {
		t.Error("performance_schema should be off on a tiny server")
	}
	if mb(t, get(kv, "innodb_buffer_pool_size")) > 64 {
		t.Error("buffer pool too large for 512 MB")
	}
	if !strings.HasPrefix(text, "# Managed by JosJis") || !strings.Contains(text, "[mysqld]") {
		t.Errorf("drop-in text: %q", text)
	}
	if n := get(PHPPool(s), "pm.max_children"); n != "3" {
		t.Errorf("max_children %s", n)
	}
	if get(PHPPool(s), "pm") != "ondemand" {
		t.Error("pools must be ondemand")
	}
}

func TestBiggerServersGetMore(t *testing.T) {
	small, large := Server{RAMMB: 2048, CPUs: 2}, Server{RAMMB: 16384, CPUs: 8}
	_, a := Postgres(small)
	_, b := Postgres(large)
	if mb(t, get(a, "shared_buffers")) >= mb(t, get(b, "shared_buffers")) {
		t.Error("shared_buffers does not grow with memory")
	}
	if AppMemoryMax(small) >= AppMemoryMax(large) {
		t.Error("app memory cap does not grow")
	}
}

func TestEstimatesAreKnownAndNonNegative(t *testing.T) {
	for _, n := range Names() {
		if Estimate(n, Server{RAMMB: 512}) < 0 {
			t.Errorf("%s", n)
		}
	}
	if Estimate("unknown", Server{RAMMB: 512}) != 0 {
		t.Error("unknown component")
	}
}

func get(kv []Setting, key string) string {
	for _, s := range kv {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

func mb(t *testing.T, v string) int {
	t.Helper()
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		t.Fatalf("no number in %q", v)
	}
	return n
}
