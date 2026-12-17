package store

import (
	"errors"
	"slices"
	"testing"
)

func TestABatchOfStudiesRacingADeleteLeavesNoDanglingStudy(t *testing.T) {
	for _, stage := range []string{"marked", "decided"} {
		t.Run(stage, func(t *testing.T) {
			be, src, w := racingStudyDelete(t)
			other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "kept"}))
			if err != nil {
				t.Fatal(err)
			}
			be.removeStage = func(id, at string) {
				if id == src && at == stage {
					be.StudyForms(w, []StudySpec{{Form: src}, {Form: other}})
				}
			}
			if err := be.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			be.removeStage = nil
			requireNoDanglingStudy(t, be, w, src)
			be.CollectHusks()
			requireNoDanglingStudy(t, be, w, src)
			snap, err := be.FormState(w)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(studiesOf(snap), other) {
				t.Fatalf("the batch lost the study of %s, which no delete touched", other)
			}
		})
	}
}

func TestADeleteLandingWhileABatchChecksKeepsTheHuskItsStudyIsOwed(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "kept"}))
	if err != nil {
		t.Fatal(err)
	}
	be.studyLanded = func(observer, source string) {
		if source == src {
			if err := be.Remove(src, false); err != nil {
				t.Error(err)
			}
		}
	}
	_, studyErr := be.StudyForms(w, []StudySpec{{Form: src}, {Form: other}})
	be.studyLanded = nil
	if studyErr != nil {
		t.Fatalf("a batch whose studies the delete saw was refused: %v", studyErr)
	}
	requireNoDanglingStudy(t, be, w, src)
	be.CollectHusks()
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the husk owed to a study that landed first was collected: %v", err)
	}
}

func TestABatchSaysGoingForASourceBeingDeletedOrMovedAndGoneForOneThatIsNot(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	release := be.HoldGoing([]string{src})
	_, err := be.StudyForms(w, []StudySpec{{Form: src}})
	release()
	if !errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a batch on a source going said %v, not that it is going", err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	be.CollectHusks()
	_, err = be.StudyForms(w, []StudySpec{{Form: src}})
	if err == nil || errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a batch on a source that is gone said %v, not no such form", err)
	}
}
