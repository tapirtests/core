package engine

import "github.com/tapirtests/core/report"

// Observer is told what happens during a run, as it happens: a shell prints
// progress, tapir ui shows it live.
//
// The engine calls the observer synchronously, from the goroutine of the run,
// and goes on as soon as it returns: an event is a notification, not a
// request for permission. An observer must not keep the engine waiting and
// must not modify the results it gets. Only things that run produce events;
// what is skipped shows up in the result of the enclosing group.
type Observer func(Event)

// EventKind tells what happened.
type EventKind string

const (
	RunStarted       EventKind = "runStarted"
	RunFinished      EventKind = "runFinished"
	GroupStarted     EventKind = "groupStarted"
	GroupFinished    EventKind = "groupFinished"
	ScenarioStarted  EventKind = "scenarioStarted"
	ScenarioFinished EventKind = "scenarioFinished"
	StepStarted      EventKind = "stepStarted"
	StepFinished     EventKind = "stepFinished"
)

// Section is a section of a group.
type Section string

const (
	SectionSetup    Section = "setup"
	SectionMain     Section = "main"
	SectionTearDown Section = "tearDown"
)

// Event is one thing that happened during a run.
//
// Path, Section, Alias and StepID tell where it happened, as far as it
// applies: a group event has only Path, a scenario event adds Section and
// Alias, a step event adds StepID.
//
// A finished event carries the result of what finished: Run, Group,
// Scenario or Step, according to Kind. RunStarted carries the run with what
// is known at the start (target, seed, start time); other started events
// carry no result.
type Event struct {
	Kind    EventKind
	Path    string  // path of the group: "/root/products"
	Section Section // section of the scenario call
	Alias   string  // alias of the scenario call
	StepID  string

	Run      *report.Run
	Group    *report.Group
	Scenario *report.Scenario
	Step     *report.Step
}

// emit tells the observer about an event, if there is one.
func (r *runner) emit(e Event) {
	if r.observer != nil {
		r.observer(e)
	}
}

// with returns a copy of the place e as an event of the given kind, with
// the result of what finished, if given.
func (e Event) with(kind EventKind, result ...any) Event {
	e.Kind = kind
	for _, res := range result {
		switch v := res.(type) {
		case *report.Scenario:
			e.Scenario = v
		case *report.Step:
			e.Step = v
		}
	}
	return e
}
