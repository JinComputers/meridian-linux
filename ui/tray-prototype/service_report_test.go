package main

import (
	"strings"
	"testing"

	"github.com/JinComputers/meridian-desktop/core"
)

func TestServiceReportContainsSafeRung(t *testing.T) {
	var b strings.Builder
	appendServiceReport(&b, []string{"Подробный журнал службы недоступен.", "Выбранная ошибка обмена (локальная ступень): silent-noise-eof-rA-tcp-p443"})
	if !strings.Contains(b.String(), "silent-noise-eof-rA-tcp-p443") {
		t.Fatal("diagnostic omitted")
	}
}

func TestAttemptLineSurvivesReportRedaction(t *testing.T) {
	var b strings.Builder
	line := "Попытка (локальная ступень): transport-refused-rA-tcp-p443"
	appendServiceReport(&b, []string{line})
	if !strings.Contains(core.ScrubLog(b.String(), core.ScrubOptions{}), line) {
		t.Fatal("attempt line changed")
	}
}
