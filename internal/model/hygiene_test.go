package model

import "testing"

func TestStaleTopicPolicy(t *testing.T) {
	defaults := DefaultStaleTopicPolicy()
	if defaults.Auto || defaults.CooldownDays != 7 || defaults.MaxPerRun != 50 {
		t.Fatal(defaults)
	}
	enable, days, limit := true, 3650, 10000
	p := HygienePolicy{
		StaleTopics: defaults,
		Projects: map[string]DoneWorkerOverride{
			"worker": {Auto: &enable, CooldownDays: &days},
			"topic":  {StaleTopics: &StaleTopicOverride{Auto: &enable, CooldownDays: &days, MaxPerRun: &limit}},
		},
	}
	if p.ForProjectTopics("worker") != defaults || p.ForProjectTopics("other") != defaults {
		t.Fatal("worker settings affected topics")
	}
	topic := p.ForProjectTopics("topic")
	if !topic.Valid() || !topic.Auto || topic.CooldownDays != days || topic.MaxPerRun != limit {
		t.Fatal(topic)
	}
	c := TopicCandidate{HygieneWorker: HygieneWorker{ActivityAgeDays: float64(days)}}
	if c.Skip(topic) != "" {
		t.Fatal("cooldown boundary should qualify")
	}
	for _, invalid := range []StaleTopicPolicy{{false, 0, 1}, {false, 3651, 1}, {false, 1, 0}, {false, 1, 10001}} {
		if invalid.Valid() {
			t.Fatal(invalid)
		}
	}
}
