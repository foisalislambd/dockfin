package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func sampleHostMetrics() (cpu float64, memUsed, memTotal, diskUsed, diskTotal int64) {
	u1, t1 := readCPU()
	time.Sleep(200 * time.Millisecond)
	u2, t2 := readCPU()
	if dt := t2 - t1; dt > 0 {
		cpu = 100 * float64(u2-u1) / float64(dt)
	}
	memTotal, memUsed = readMem()
	diskTotal, diskUsed = readDisk("/")
	return
}

func readCPU() (used, total uint64) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0
	}
	// user nice system idle iowait irq softirq steal [guest guest_nice]
	// guest time is already counted inside user/nice, so stop at steal.
	var vals [8]uint64
	for i := 0; i < 8 && i+1 < len(fields); i++ {
		vals[i], _ = strconv.ParseUint(fields[i+1], 10, 64)
		total += vals[i]
	}
	used = total - vals[3] - vals[4] // minus idle and iowait
	return
}

func readMem() (total, used int64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	var avail int64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n, _ := strconv.ParseInt(fields[1], 10, 64)
		if n < 0 {
			continue
		}
		n *= 1024
		switch fields[0] {
		case "MemTotal:":
			total = n
		case "MemAvailable:":
			avail = n
		}
	}
	if total > avail {
		used = total - avail
	}
	return total, used
}

func readDisk(path string) (total, used int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	total = int64(st.Blocks) * int64(st.Bsize)
	free := int64(st.Bavail) * int64(st.Bsize)
	if total > free {
		used = total - free
	}
	return total, used
}
