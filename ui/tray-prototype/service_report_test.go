package main

import (
	"strings"
	"testing"
)

func TestServiceReportContainsSafeRung(t *testing.T) {
	var b strings.Builder
	appendServiceReport(&b, []string{"Подробный журнал службы недоступен.", "Выбранная ошибка обмена (локальная ступень): silent-noise-eof-rA-tcp-p443"})
	if !strings.Contains(b.String(), "silent-noise-eof-rA-tcp-p443") {
		t.Fatal("diagnostic omitted")
	}
}
