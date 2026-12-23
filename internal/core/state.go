package core

import (
	"fmt"
	"sync"
	"time"
)

// State is a setting plus everything currently known about it on this system.
type State struct {
	S       *Setting
	R       Reading   // primary target
	Also    []Reading // secondary targets, same order as S.Also
	Live    string    // running value, when S.Live is defined and worked
	HasLive bool
	Svc     *SvcStatus // services: nil when runit is not supervising it
}

// Value is the value in effect according to the files, and where it came from:
// "set" (in the edited file), "inherited" (fallback file), "default",
// "running" (only the live system knows), or "unset".
func (st *State) Value() (val, origin string) {
	switch {
	case st.R.Set:
		return st.R.Value, "set"
	case st.R.Count > 0:
		return st.R.Value, "inherited"
	case st.S.Default != "":
		return st.S.Default, "default"
	case st.HasLive:
		return st.Live, "running"
	}
	return "", "unset"
}

// Problems lists inconsistencies a person should know about.
func (st *State) Problems() []string {
	var out []string
	if st.R.Err != nil {
		out = append(out, st.R.Err.Error())
	}
	if st.R.Count > 1 {
		out = append(out, fmt.Sprintf("defined %d times in %s; edit the file to change it", st.R.Count, st.R.Source))
	}
	if st.R.Nested {
		out = append(out, "set inside an indented block in "+st.R.Source+"; edit the file to change it")
	}
	val, origin := st.Value()
	for i, a := range st.Also {
		if a.Err != nil {
			out = append(out, a.Err.Error())
		} else if a.Set && origin != "unset" && a.Value != val {
			out = append(out, fmt.Sprintf("%s says %q instead", st.S.Also[i].File, a.Value))
		}
	}
	if st.Svc != nil && !st.Svc.Running && val == ServiceOn {
		out = append(out, "enabled but not running; it may be failing to start")
	}
	if st.HasLive && origin != "running" && origin != "unset" && st.Live != val {
		out = append(out, fmt.Sprintf("running system has %q; the configured value is not active yet", st.Live))
	}
	return out
}

// Editable reports whether rule-based editing is safe for this setting.
func (st *State) Editable() bool { return st.R.Count <= 1 && !st.R.Nested }

// LoadStates reads every setting; live commands run concurrently.
func LoadStates(reg *Registry, fsys FS) map[string]*State {
	out := map[string]*State{}
	var wg sync.WaitGroup
	for _, s := range reg.All() {
		st := &State{S: s, R: Read(fsys, s.Primary())}
		for _, t := range s.Also {
			st.Also = append(st.Also, Read(fsys, t))
		}
		out[s.ID] = st
		if s.Live != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if v, err := shOutput(s.Live, 3*time.Second); err == nil {
					st.Live, st.HasLive = v, true
				}
			}()
		}
	}
	wg.Wait()
	RefreshServices(out)
	return out
}

// RefreshServices updates the process state of service settings in place.
func RefreshServices(states map[string]*State) {
	var status map[string]SvcStatus
	for _, st := range states {
		if st.S.Backend != "service" {
			continue
		}
		if status == nil {
			status = ServiceStatus()
		}
		st.Svc = nil
		if s, ok := status[st.S.Key]; ok {
			st.Svc = &s
		}
	}
}
