package core

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// SvcStatus is what the process table shows for a runit service. It is read
// from /proc, so it needs no privileges (unlike `sv status`).
type SvcStatus struct {
	Running bool
	PID     int
	Up      time.Duration
}

var logDaemons = map[string]bool{"vlogger": true, "svlogd": true, "logger": true}

// ServiceStatus maps each supervised service to its state: a `runsv NAME`
// process means it is supervised; a child that is not the logger means the
// service itself is up.
func ServiceStatus() map[string]SvcStatus {
	type proc struct {
		pid, ppid int
		comm      string
		start     float64 // seconds since boot
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var procs []proc
	supervisors := map[int]string{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// "pid (comm) state ppid ... starttime(22nd)"; comm may hold spaces.
		s := string(stat)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < open {
			continue
		}
		f := strings.Fields(s[end+1:])
		if len(f) < 20 {
			continue
		}
		p := proc{pid: pid, comm: s[open+1 : end]}
		p.ppid, _ = strconv.Atoi(f[1])
		ticks, _ := strconv.ParseFloat(f[19], 64)
		p.start = ticks / 100 // USER_HZ
		procs = append(procs, p)
		if p.comm == "runsv" {
			if cmd, err := os.ReadFile("/proc/" + e.Name() + "/cmdline"); err == nil {
				if args := strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00"); len(args) == 2 {
					supervisors[pid] = args[1]
				}
			}
		}
	}
	var uptime float64
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		uptime, _ = strconv.ParseFloat(strings.Fields(string(b))[0], 64)
	}
	out := map[string]SvcStatus{}
	for _, name := range supervisors {
		out[name] = SvcStatus{}
	}
	for _, p := range procs {
		name, ok := supervisors[p.ppid]
		if !ok || logDaemons[p.comm] {
			continue
		}
		out[name] = SvcStatus{Running: true, PID: p.pid, Up: time.Duration((uptime - p.start) * float64(time.Second))}
	}
	return out
}

// Short formats an uptime compactly: 42s, 17m, 5h, 3d.
func (s SvcStatus) Short() string {
	switch d := s.Up; {
	case !s.Running:
		return "down"
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	}
}
