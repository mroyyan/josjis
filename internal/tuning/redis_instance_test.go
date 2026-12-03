package tuning

import "testing"

func TestRedisInstanceMemory(t *testing.T) {
	for ram, want := range map[int]int{442: 16, 1024: 32, 4096: 128, 65536: 128} {
		if got := RedisInstanceDefaultMB(Server{RAMMB: ram}); got != want {
			t.Errorf("%d MB server: default %d, want %d", ram, got, want)
		}
	}
	if RedisInstanceFootprintMB(32) != 40 || RedisInstanceMemoryMaxMB(32) != 32+16+24 {
		t.Error("footprint or MemoryMax")
	}
	small := Server{RAMMB: 442}
	if RedisInstanceMemoryOK(small, 15) || !RedisInstanceMemoryOK(small, 16) || !RedisInstanceMemoryOK(small, 110) || RedisInstanceMemoryOK(small, 111) {
		t.Error("bounds on a 442 MB server")
	}
	if RedisInstanceMemoryOK(Server{RAMMB: 1 << 20}, RedisInstanceMaxMB+1) {
		t.Error("above the maximum")
	}
}

func TestRedisInstanceFitsAndWarns(t *testing.T) {
	small := Server{RAMMB: 442}
	// 442 - 130 reserve - 150 installed = 162 left: a 16 MB instance (24 MB) fits.
	if ok, left := RedisInstanceFits(small, 130, 150, 0, 16); !ok || left != 162 {
		t.Errorf("first: %v %d", ok, left)
	}
	if ok, _ := RedisInstanceFits(small, 130, 150, 144, 16); ok {
		t.Error("an instance that does not fit was accepted")
	}
	if ok, _ := RedisInstanceFits(small, 130, 400, 0, 16); ok {
		t.Error("no room at all")
	}
	if RedisInstanceWarning(small, 24) == "" {
		t.Error("a tiny server must be warned")
	}
	if RedisInstanceWarning(Server{RAMMB: 8192}, 100) != "" || RedisInstanceWarning(Server{RAMMB: 8192}, 2000) == "" {
		t.Error("warning on a big server")
	}
}
