// Package tuning turns the server's memory and CPU count into settings for the
// components the panel installs. Everything here is a pure function, so the
// numbers can be tested without a server.
package tuning

import (
	"fmt"
	"sort"
	"strings"
)

// Profile names, from smallest to largest server.
type Profile string

const (
	Tiny   Profile = "tiny"   // up to 768 MB
	Small  Profile = "small"  // up to 3 GB
	Medium Profile = "medium" // up to 12 GB
	Large  Profile = "large"
)

// Server is what the tuning is based on.
type Server struct {
	RAMMB int
	CPUs  int
	// RedisMemorySet is true when the admin set maxmemory in redis.conf
	// themselves; the Redis drop-in then leaves memory and eviction alone.
	RedisMemorySet bool
}

// Detect picks a profile from total memory.
func Detect(s Server) Profile {
	switch {
	case s.RAMMB <= 768:
		return Tiny
	case s.RAMMB <= 3072:
		return Small
	case s.RAMMB <= 12288:
		return Medium
	}
	return Large
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Setting is one key and value in a component's configuration.
type Setting struct{ Key, Value string }

func render(header string, kv []Setting, sep string) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	b.WriteString(header)
	for _, s := range kv {
		fmt.Fprintf(&b, "%s%s%s\n", s.Key, sep, s.Value)
	}
	return b.String()
}

// MariaDB returns a drop-in for [mysqld].
func MariaDB(s Server) (string, []Setting) {
	p := Detect(s)
	pool := map[Profile]int{
		Tiny:   clamp(s.RAMMB/10, 32, 64),
		Small:  clamp(s.RAMMB/4, 128, 512),
		Medium: clamp(s.RAMMB*35/100, 512, 4096),
		Large:  clamp(s.RAMMB/2, 2048, 16384),
	}[p]
	conns := map[Profile]int{Tiny: 25, Small: 60, Medium: 150, Large: 300}[p]
	perfSchema := "OFF"
	if p == Medium || p == Large {
		perfSchema = "ON"
	}
	kv := []Setting{
		{"innodb_buffer_pool_size", fmt.Sprintf("%dM", pool)},
		{"max_connections", fmt.Sprint(conns)},
		{"performance_schema", perfSchema},
		{"key_buffer_size", fmt.Sprintf("%dM", clamp(s.RAMMB/64, 4, 64))},
		{"tmp_table_size", fmt.Sprintf("%dM", clamp(s.RAMMB/32, 16, 128))},
		{"max_heap_table_size", fmt.Sprintf("%dM", clamp(s.RAMMB/32, 16, 128))},
		{"thread_cache_size", fmt.Sprint(clamp(s.CPUs*2, 4, 32))},
		{"table_open_cache", fmt.Sprint(map[Profile]int{Tiny: 200, Small: 400, Medium: 1000, Large: 2000}[p])},
	}
	return render("[mysqld]\n", kv, " = "), kv
}

// Postgres returns a drop-in for postgresql.conf.
func Postgres(s Server) (string, []Setting) {
	p := Detect(s)
	conns := map[Profile]int{Tiny: 20, Small: 50, Medium: 100, Large: 200}[p]
	shared := map[Profile]int{
		Tiny:   clamp(s.RAMMB/16, 24, 48),
		Small:  clamp(s.RAMMB/4, 128, 768),
		Medium: clamp(s.RAMMB/4, 768, 3072),
		Large:  clamp(s.RAMMB/4, 3072, 16384),
	}[p]
	work := clamp(s.RAMMB/4/conns, 1, 64)
	kv := []Setting{
		{"max_connections", fmt.Sprint(conns)},
		{"shared_buffers", fmt.Sprintf("%dMB", shared)},
		{"effective_cache_size", fmt.Sprintf("%dMB", clamp(s.RAMMB/2, 64, 65536))},
		{"work_mem", fmt.Sprintf("%dMB", work)},
		{"maintenance_work_mem", fmt.Sprintf("%dMB", clamp(s.RAMMB/16, 16, 1024))},
		{"max_worker_processes", fmt.Sprint(clamp(s.CPUs, 2, 16))},
		{"max_parallel_workers", fmt.Sprint(clamp(s.CPUs, 1, 8))},
	}
	return render("", kv, " = "), kv
}

// RedisBusyReplyMS is how long a Lua script may run before Redis starts to
// answer BUSY to other clients (and allows SCRIPT KILL). Redis's default is
// 5000; the watchdog (redis.unstick) acts on the BUSY answer.
const RedisBusyReplyMS = 2000

// Redis returns a systemd drop-in that starts Redis with a busy-reply
// threshold and, unless the admin set maxmemory in redis.conf, a memory cap
// with LRU eviction. The cap (an eighth of the RAM, at least 64 MB) leaves
// room for MariaDB and PHP; it is a cache shared by all sites, so when it is
// full the least recently used keys go instead of every site's writes failing.
func Redis(s Server) (string, int) {
	mb := clamp(s.RAMMB/8, 64, 4096)
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n[Service]\nExecStart=\n")
	fmt.Fprintf(&b, "ExecStart=/usr/bin/redis-server /etc/redis/redis.conf --supervised systemd --daemonize no --busy-reply-threshold %d", RedisBusyReplyMS)
	if s.RedisMemorySet {
		b.WriteString("\n")
		return b.String(), 0
	}
	fmt.Fprintf(&b, " --maxmemory %dmb --maxmemory-policy allkeys-lru\n", mb)
	return b.String(), mb
}

// Per-site Redis instances (the opt-in mode where a site's object cache runs
// in a Redis server of its own, so a runaway Lua script blocks only that site).
const (
	// RedisInstanceMinMB and RedisInstanceMaxMB bound one instance's maxmemory.
	RedisInstanceMinMB = 16
	RedisInstanceMaxMB = 1024
	// RedisInstanceOverheadMB is what an idle Redis process (code, jemalloc,
	// Lua, client buffers) takes besides its data.
	RedisInstanceOverheadMB = 8
)

// RedisInstanceDefaultMB is the maxmemory of a new instance: a thirty-second
// of the RAM, between 16 and 128 MB. A 442 MB server gets 16 MB, a 4 GB one 128.
func RedisInstanceDefaultMB(s Server) int {
	return clamp(s.RAMMB/32, RedisInstanceMinMB, 128)
}

// RedisInstanceFootprintMB is what one instance can take of the server's
// memory when its cache is full: maxmemory plus the idle process.
func RedisInstanceFootprintMB(maxMemoryMB int) int {
	return maxMemoryMB + RedisInstanceOverheadMB
}

// RedisInstanceMemoryMaxMB is the systemd MemoryMax of the instance's unit:
// maxmemory plus half again for fragmentation and buffers, plus 24 MB. The
// instance never forks (no persistence), so there is no copy-on-write spike.
func RedisInstanceMemoryMaxMB(maxMemoryMB int) int {
	return maxMemoryMB + maxMemoryMB/2 + 24
}

// RedisInstanceMemoryOK says whether maxmemory is allowed on this server:
// within the bounds and at most a quarter of the RAM.
func RedisInstanceMemoryOK(s Server, maxMemoryMB int) bool {
	return maxMemoryMB >= RedisInstanceMinMB && maxMemoryMB <= RedisInstanceMaxMB && maxMemoryMB <= s.RAMMB/4
}

// RedisInstanceFits says whether another instance fits: the footprints of the
// instances there already are (instancesMB) and of the other components
// (usedMB) must leave room for it within the RAM less the system's reserve.
// It returns the memory that is left to give (negative when over).
func RedisInstanceFits(s Server, reserveMB, usedMB, instancesMB, maxMemoryMB int) (bool, int) {
	left := s.RAMMB - reserveMB - usedMB - instancesMB
	return RedisInstanceFootprintMB(maxMemoryMB) <= left, left
}

// RedisInstanceWarning is a hint, not a refusal, for a server where several
// instances take a noticeable part of the memory: on the tiny profile, or when
// all instances together could take more than an eighth of the RAM (what the
// shared Redis is capped at). It is "" otherwise.
func RedisInstanceWarning(s Server, totalFootprintMB int) string {
	switch {
	case Detect(s) == Tiny:
		return fmt.Sprintf("this is a small server (%d MB): each instance can take up to its maxmemory plus about %d MB, and the shared Redis (about 10 MB) stays installed; one shared Redis costs less", s.RAMMB, RedisInstanceOverheadMB)
	case totalFootprintMB > s.RAMMB/8:
		return fmt.Sprintf("the instances can take up to %d MB together, more than an eighth of the memory", totalFootprintMB)
	}
	return ""
}

// MongoDBCacheMB is the WiredTiger cache for this server, in MB. MongoDB's
// own default is half of (RAM - 1 GB), at least 256 MB, which assumes that
// mongod is alone on the machine; here it shares the server with a web
// server, PHP and maybe another database, so it gets less. The smallest
// cache MongoDB accepts is 0.256 GB.
func MongoDBCacheMB(s Server) int {
	p := Detect(s)
	return map[Profile]int{
		Tiny:   MongoDBMinCacheMB,
		Small:  clamp(s.RAMMB/6, MongoDBMinCacheMB, 512),
		Medium: clamp(s.RAMMB/4, 512, 2048),
		Large:  clamp(s.RAMMB*35/100, 2048, 16384),
	}[p]
}

// MongoDBMinCacheMB is the smallest WiredTiger cache mongod starts with (0.256 GB, rounded up).
const MongoDBMinCacheMB = 266

// MongoDBOverheadMB is what mongod takes besides its cache: connections,
// diagnostic data capture, the query engine and the allocator's slack.
const MongoDBOverheadMB = 180

// MongoDB returns the whole mongod configuration file. Only the settings
// below are managed, and nothing in it is taken from a client: the server
// listens on 127.0.0.1 and a unix socket only, every client must log in,
// server-side JavaScript is off, and the journal (always on since MongoDB
// 6.1) is written every 100 ms.
func MongoDB(s Server) (string, []Setting) {
	cache := MongoDBCacheMB(s)
	// In hundredths of a GB, rounded up, so the smallest cache stays at 0.26.
	h := (cache*100 + 1023) / 1024
	gb := fmt.Sprintf("%d.%02d", h/100, h%100)
	kv := []Setting{
		{"storage.wiredTiger.engineConfig.cacheSizeGB", gb},
		{"storage.journal.commitIntervalMs", "100"},
		{"net.bindIp", "127.0.0.1"},
		{"net.unixDomainSocket.pathPrefix", "/run/mongodb"},
		{"security.authorization", "enabled"},
		{"security.javascriptEnabled", "false"},
	}
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	b.WriteString("# Listens on 127.0.0.1 and a unix socket only; every client must log in.\n")
	b.WriteString("storage:\n  dbPath: /var/lib/mongodb\n  journal:\n    commitIntervalMs: 100\n  wiredTiger:\n    engineConfig:\n      cacheSizeGB: " + gb + "\n")
	b.WriteString("systemLog:\n  destination: file\n  path: /var/log/mongodb/mongod.log\n  logAppend: true\n")
	b.WriteString("net:\n  port: 27017\n  bindIp: 127.0.0.1\n  ipv6: false\n  unixDomainSocket:\n    enabled: true\n    pathPrefix: /run/mongodb\n    filePermissions: 0700\n")
	b.WriteString("security:\n  authorization: enabled\n  javascriptEnabled: false\n")
	b.WriteString("processManagement:\n  timeZoneInfo: /usr/share/zoneinfo\n")
	return b.String(), kv
}

// PHPPool returns the process manager settings for one PHP-FPM pool. Pools are
// "ondemand": no worker runs until a request arrives, and idle ones exit.
func PHPPool(s Server) []Setting {
	p := Detect(s)
	return []Setting{
		{"pm", "ondemand"},
		{"pm.max_children", fmt.Sprint(map[Profile]int{Tiny: 3, Small: 6, Medium: 12, Large: 24}[p])},
		{"pm.process_idle_timeout", "10s"},
		{"pm.max_requests", "500"},
		{"php_admin_value[memory_limit]", map[Profile]string{Tiny: "96M", Small: "128M", Medium: "192M", Large: "256M"}[p]},
	}
}

// AppMemoryMax is the memory cap for one application service, in MB.
func AppMemoryMax(s Server) int {
	return map[Profile]int{Tiny: 128, Small: 256, Medium: 512, Large: 1024}[Detect(s)]
}

// Estimate is the rough resident memory of a component under this profile, in
// MB, for the budget shown in the wizard. They are estimates, not promises.
func Estimate(component string, s Server) int {
	p := Detect(s)
	if strings.HasPrefix(component, "php") && component != "php" {
		return 0 // extra PHP versions use memory only through the sites that run on them
	}
	switch component {
	case "nginx":
		return 10 // measured with one site (see docs/performance.md)
	case "caddy":
		return 43 // measured with one site
	case "apache":
		return 30
	case "postgresql":
		return map[Profile]int{Tiny: 45, Small: 90, Medium: 250, Large: 600}[p]
	case "mariadb":
		return map[Profile]int{Tiny: 90, Small: 200, Medium: 500, Large: 1200}[p]
	case "redis":
		return 10
	case "mongodb":
		return MongoDBCacheMB(s) + MongoDBOverheadMB
	case "crowdsec":
		return 100
	case "keepalived":
		return 5
	case "docker":
		return 80
	case "clamav":
		return 1100 // clamd holds the signature database in memory
	case "php":
		return map[Profile]int{Tiny: 40, Small: 80, Medium: 160, Large: 300}[p]
	case "nodejs", "golang", "git":
		return 0 // per application, not per install
	}
	return 0
}

// Names lists the components Estimate knows, for tests and the wizard.
func Names() []string {
	n := []string{"nginx", "caddy", "apache", "postgresql", "mariadb", "mongodb", "redis", "php", "nodejs", "golang", "git"}
	sort.Strings(n)
	return n
}
