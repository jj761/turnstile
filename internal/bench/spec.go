// Package bench orchestrates reproducible multi-container benchmark runs.
package bench

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Spec defines an experiment configuration loaded from experiments/*.yaml.
type Spec struct {
	Name         string             `yaml:"name" json:"name"`
	Title        string             `yaml:"title" json:"title"`
	Target       string             `yaml:"target" json:"target"`
	Turnstile    TurnstileSpec      `yaml:"turnstile" json:"turnstile"`
	Gradebook    GradebookSpec      `yaml:"gradebook" json:"gradebook"`
	Crowd        CrowdSpec          `yaml:"crowd" json:"crowd"`
	Actions      []ActionSpec       `yaml:"actions" json:"actions,omitempty"`
	PassCriteria map[string]float64 `yaml:"pass_criteria" json:"pass_criteria,omitempty"`
}

// TurnstileSpec configures Turnstile replica count and env overrides for a run.
type TurnstileSpec struct {
	Nodes int               `yaml:"nodes" json:"nodes"`
	Env   map[string]string `yaml:"env" json:"env,omitempty"`
	Admin []AdminCallSpec   `yaml:"admin" json:"admin,omitempty"`
}

// GradebookSpec configures gradebook env overrides for a run.
type GradebookSpec struct {
	Env map[string]string `yaml:"env" json:"env,omitempty"`
}

// AdminCallSpec describes an HTTP admin call executed before the crowd starts.
type AdminCallSpec struct {
	Method string         `yaml:"method" json:"method"`
	URL    string         `yaml:"url" json:"url"`
	Body   map[string]any `yaml:"body" json:"body,omitempty"`
}

// CrowdSpec configures the crowd arrival profile and parameters.
type CrowdSpec struct {
	Profile       string        `yaml:"profile" json:"profile"`
	Users         int           `yaml:"users" json:"users"`
	Duration      time.Duration `yaml:"duration" json:"duration"`
	PeakRate      float64       `yaml:"peak_rate" json:"peak_rate"`
	Rate          float64       `yaml:"rate" json:"rate"`
	SpikeFraction float64       `yaml:"spike_fraction" json:"spike_fraction"`
	SpikeSeconds  float64       `yaml:"spike_seconds" json:"spike_seconds"`
	BeforeUsers   int           `yaml:"before_users" json:"before_users"`
	BeforeSeconds float64       `yaml:"before_seconds" json:"before_seconds"`
	AfterUsers    int           `yaml:"after_users" json:"after_users"`
	AfterSeconds  float64       `yaml:"after_seconds" json:"after_seconds"`
	Seed          uint64        `yaml:"seed" json:"seed"`
	IPPool        int           `yaml:"ip_pool" json:"ip_pool"`
	QueueAbandon  float64       `yaml:"queue_abandon" json:"queue_abandon"`
}

// ActionSpec describes a timed chaos/admin action relative to CROWD_T0.
type ActionSpec struct {
	At      time.Duration  `yaml:"at" json:"at"`
	Do      string         `yaml:"do" json:"do"` // http | docker_kill | docker_start | compose_restart
	Service string         `yaml:"service" json:"service,omitempty"`
	Method  string         `yaml:"method" json:"method,omitempty"`
	URL     string         `yaml:"url" json:"url,omitempty"`
	Body    map[string]any `yaml:"body" json:"body,omitempty"`
}

// LoadSpec parses and validates an experiment YAML file.
func LoadSpec(path string) (Spec, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // user-specified experiment path
	if err != nil {
		return Spec{}, fmt.Errorf("read spec %s: %w", path, err)
	}
	var s Spec
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return Spec{}, fmt.Errorf("parse spec %s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return Spec{}, fmt.Errorf("invalid spec %s: %w", path, err)
	}
	return s, nil
}

// Validate checks required fields and bounds on Spec.
func (s Spec) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	if s.Target == "" {
		return fmt.Errorf("target is required")
	}
	switch s.Crowd.Profile {
	case "results_day":
		if s.Crowd.Users <= 0 || s.Crowd.Duration <= 0 {
			return fmt.Errorf("results_day requires users > 0 and duration > 0")
		}
	case "ramp":
		if s.Crowd.PeakRate <= 0 || s.Crowd.Duration <= 0 {
			return fmt.Errorf("ramp requires peak_rate > 0 and duration > 0")
		}
	case "steady":
		if s.Crowd.Rate <= 0 || s.Crowd.Duration <= 0 {
			return fmt.Errorf("steady requires rate > 0 and duration > 0")
		}
	case "prequeue":
		if s.Crowd.BeforeSeconds <= 0 || (s.Crowd.BeforeUsers+s.Crowd.AfterUsers) <= 0 {
			return fmt.Errorf("prequeue requires before_seconds > 0 and total users > 0")
		}
	case "abuse":
		// Adversarial verification suite (`crowd abuse`) requires no arrival rate fields.
	default:
		return fmt.Errorf("unknown crowd.profile %q", s.Crowd.Profile)
	}
	return nil
}
