package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
)

// Validate the AGR contract on saves as well as in the browser. The browser
// additionally resolves the target scene and checks joint ranges against it.
func ag3CheckAnimation(b []byte) error {
	type frame struct {
		Time  *float64        `json:"time"`
		Value json.RawMessage `json:"value"`
	}
	type track struct {
		ID            string   `json:"id"`
		Name          *string  `json:"name"`
		Target        []string `json:"target"`
		Channel       string   `json:"channel"`
		Interpolation *string  `json:"interpolation"`
		Keyframes     []frame  `json:"keyframes"`
	}
	var d struct {
		Target   string  `json:"target"`
		Duration float64 `json:"duration"`
		Loop     *bool   `json:"loop"`
		Tracks   []track `json:"tracks"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	if _, err := ag3Path(d.Target); err != nil || !ag3IsDesignPath(d.Target) {
		return errors.New("Animation requires a project-relative AG3 or AGA target")
	}
	if !(d.Duration > 0 && d.Duration <= 86400) || d.Tracks == nil || len(d.Tracks) > 500 {
		return errors.New("Animation requires duration 0 < seconds <= 86400 and a tracks array of at most 500 entries")
	}
	ids := map[string]bool{}
	channels := map[string]map[string]bool{}
	total := 0
	validID := func(s string) bool { return strings.TrimSpace(s) != "" && len([]rune(s)) <= 200 }
	validNumber := func(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) && math.Abs(n) <= 1e9 }
	// JSON null is not a numeric value; use pointers to distinguish it from zero.
	scalar := func(raw json.RawMessage) bool {
		var v *float64
		return json.Unmarshal(raw, &v) == nil && v != nil && validNumber(*v)
	}
	vector := func(raw json.RawMessage) bool {
		var v []*float64
		if json.Unmarshal(raw, &v) != nil || len(v) != 3 {
			return false
		}
		for _, n := range v {
			if n == nil || !validNumber(*n) {
				return false
			}
		}
		return true
	}
	for _, t := range d.Tracks {
		if !validID(t.ID) || ids[t.ID] {
			return errors.New("Missing or duplicate animation track ID")
		}
		ids[t.ID] = true
		if len(t.Target) == 0 || len(t.Target) > 14 {
			return fmt.Errorf("%s: invalid target path", t.ID)
		}
		for _, id := range t.Target {
			if !validID(id) {
				return fmt.Errorf("%s: invalid target ID", t.ID)
			}
		}
		switch t.Channel {
		case "position", "rotation", "joint":
		default:
			return fmt.Errorf("%s: invalid channel", t.ID)
		}
		if t.Interpolation != nil && *t.Interpolation != "linear" && *t.Interpolation != "step" {
			return fmt.Errorf("%s: invalid interpolation", t.ID)
		}
		raw, _ := json.Marshal(t.Target)
		k := string(raw)
		m := channels[k]
		if m == nil {
			m = map[string]bool{}
			channels[k] = m
		}
		if m[t.Channel] || m["joint"] || (t.Channel == "joint" && len(m) > 0) {
			return fmt.Errorf("%s: conflicting tracks", t.ID)
		}
		m[t.Channel] = true
		if len(t.Keyframes) == 0 || len(t.Keyframes) > 2000 {
			return fmt.Errorf("%s: expected 1–2000 keyframes", t.ID)
		}
		prev := -1.0
		for _, f := range t.Keyframes {
			total++
			if total > 10000 {
				return errors.New("Maximum 10000 keyframes")
			}
			if f.Time == nil || *f.Time < 0 || *f.Time > d.Duration || *f.Time <= prev {
				return fmt.Errorf("%s: invalid or unordered keyframe time", t.ID)
			}
			prev = *f.Time
			if (t.Channel == "joint" && !scalar(f.Value)) || (t.Channel != "joint" && !vector(f.Value)) {
				return fmt.Errorf("%s: invalid keyframe value", t.ID)
			}
		}
	}
	return nil
}
func ag3IsDesignPath(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".ag3", ".aga":
		return true
	}
	return false
}
