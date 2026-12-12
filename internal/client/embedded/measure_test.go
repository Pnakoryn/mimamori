// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// TestMeasure downloads MIMAMORI_MEASURE torrents of MIMAMORI_MEASURE_MIB MiB each (default 64)
// at once from a seeder in a child process, over loopback, and reports this process's peak
// memory, CPU time and throughput: the measurement ADR 0003 asks for in the LXC before a
// release. Linux only (it reads /proc). Off unless the variable is set:
//
//	CGO_ENABLED=0 GOOS=linux go test -c -o embedded.test ./internal/client/embedded
//	MIMAMORI_MEASURE=20 GOMAXPROCS=1 ./embedded.test -test.run '^TestMeasure$' -test.v
//
// MIMAMORI_MEASURE_CHILD_CPUS (e.g. "1-3") pins the seeder to other CPUs with taskset, so that
// the leecher alone is held to the CPU it was pinned to.
func TestMeasure(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("MIMAMORI_MEASURE"))
	if n == 0 {
		t.Skip("set ENGINESPIKE_MEASURE to the number of torrents")
	}
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	mib := 64
	if v, err := strconv.Atoi(os.Getenv("MIMAMORI_MEASURE_MIB")); err == nil {
		mib = v
	}
	dir := t.TempDir()
	var files [][]byte
	var hashes []string
	for i := range n {
		file, hash, _ := makeTorrent(t, dir, fmt.Sprintf("episode-%02d.mkv", i+1), mib<<20)
		if err := os.WriteFile(filepath.Join(dir, hash+".torrent"), file, 0o600); err != nil {
			t.Fatal(err)
		}
		files, hashes = append(files, file), append(hashes, hash)
	}
	debug.FreeOSMemory() // the payloads were generated in memory
	base := procStatus(t)

	args := []string{os.Args[0], "-test.run=^TestHelperSeeder$"}
	if cpus := os.Getenv("MIMAMORI_MEASURE_CHILD_CPUS"); cpus != "" {
		args = append([]string{"taskset", "-c", cpus}, args...)
	}
	child := exec.CommandContext(t.Context(), args[0], args[1:]...) //nolint:gosec // the test binary itself
	child.Env = append(os.Environ(), "MIMAMORI_MEASURE_SEED_DIR="+dir)
	stdin, _ := child.StdinPipe()
	stdout, _ := child.StdoutPipe()
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = child.Wait() })
	var addr string
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		if a, ok := strings.CutPrefix(sc.Text(), "ADDR "); ok {
			addr = a
			break
		}
	}
	if addr == "" {
		t.Fatal("the seeder did not start")
	}

	save := t.TempDir()
	o := testOptions(t)
	o.Ratio, o.StallAfter = 0, 10*time.Second
	e := open(t, o)
	started := procStatus(t)
	cpu0, t0 := cpuSeconds(t), time.Now()
	for i, f := range files {
		if err := e.Add(context.Background(), client.AddRequest{TorrentFile: f, InfoHash: hashes[i], SavePath: save}); err != nil {
			t.Fatal(err)
		}
		_ = e.AddPeer(hashes[i], addr)
	}
	var peakHeap uint64
	stalls := 0
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	for {
		metrics.Read(sample)
		peakHeap = max(peakHeap, sample[0].Value.Uint64())
		ts, _ := e.List(context.Background(), "")
		done := 0
		for _, tr := range ts {
			switch tr.State {
			case client.StateCompleted:
				done++
			case client.StateStalled:
				// A dropped connection (a handshake timing out on a busy core) leaves the
				// torrent without peers; the stall rule offers the address again.
				stalls++
			default:
				// Still running.
			}
		}
		if done == n {
			break
		}
		if time.Since(t0) > 10*time.Minute {
			t.Fatalf("%d of %d done after 10 minutes", done, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	wall, cpu := time.Since(t0), cpuSeconds(t)-cpu0
	end := procStatus(t)
	time.Sleep(5 * time.Second) // all torrents complete, connected, idle
	runtime.GC()
	idle := procStatus(t)
	total := float64(n * mib)
	t.Logf("%d torrents x %d MiB, GOMAXPROCS %d, %d polls found a torrent without peers", n, mib, runtime.GOMAXPROCS(0), stalls)
	t.Logf("wall %.1fs, %.0f MiB/s, CPU %.1fs (%.0f%% of one core, %.1f ms per MiB)",
		wall.Seconds(), total/wall.Seconds(), cpu, 100*cpu/wall.Seconds(), 1000*cpu/total)
	for _, p := range []struct {
		when string
		m    map[string]int64
	}{{"before the engine", base}, {"engine started", started}, {"at completion", end}, {"idle after GC", idle}} {
		t.Logf("%-17s RSS %4d MiB = anonymous %4d + file-backed %4d", p.when, p.m["VmRSS"]>>10, p.m["RssAnon"]>>10, (p.m["RssFile"]+p.m["RssShmem"])>>10)
	}
	t.Logf("peak Go heap %d MiB", peakHeap>>20)
}

// TestHelperSeeder is the seeder process of TestMeasure.
func TestHelperSeeder(t *testing.T) {
	dir := os.Getenv("MIMAMORI_MEASURE_SEED_DIR")
	if dir == "" {
		t.Skip("run by TestMeasure")
	}
	o := testOptions(t)
	o.Ratio = 0
	paths, _ := filepath.Glob(filepath.Join(dir, "*.torrent"))
	for _, p := range paths {
		file, _ := os.ReadFile(p)
		storeTorrent(t, o, file, dir, false)
	}
	e := open(t, o)
	for {
		ts, _ := e.List(context.Background(), "")
		done := 0
		for _, tr := range ts {
			if tr.Progress == 1 {
				done++
			}
		}
		if done == len(paths) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println("ADDR " + e.Addr())
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n') // until the parent closes stdin
}

// procStatus returns the kB values of /proc/self/status (VmRSS, VmHWM, ...).
func procStatus(t *testing.T) map[string]int64 {
	t.Helper()
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int64{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if f := strings.Fields(v); ok && len(f) == 2 && f[1] == "kB" {
			m[k], _ = strconv.ParseInt(f[0], 10, 64)
		}
	}
	return m
}

// cpuSeconds is this process's user + system CPU time (/proc/self/stat, 100 ticks per second).
func cpuSeconds(t *testing.T) float64 {
	t.Helper()
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
	utime, _ := strconv.ParseFloat(f[11], 64)
	stime, _ := strconv.ParseFloat(f[12], 64)
	return (utime + stime) / 100
}
