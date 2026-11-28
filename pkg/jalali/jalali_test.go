package jalali_test

import (
	"testing"
	"time"

	"github.com/onionj/lili-agent/pkg/jalali"
	"github.com/stretchr/testify/assert"
)

func TestGregorianToJalali(t *testing.T) {
	// 2026-03-21 is 1405-01-01 (Nowruz)
	jy, jm, jd := jalali.GregorianToJalali(2026, 3, 21)
	assert.Equal(t, 1405, jy)
	assert.Equal(t, 1, jm)
	assert.Equal(t, 1, jd)

	// 2024-03-20 is 1403-01-01
	jy, jm, jd = jalali.GregorianToJalali(2024, 3, 20)
	assert.Equal(t, 1403, jy)
	assert.Equal(t, 1, jm)
	assert.Equal(t, 1, jd)
}

func TestFormat(t *testing.T) {
	tm := time.Date(2026, 3, 21, 10, 30, 0, 0, time.UTC)
	// UTC 10:30 is Tehran 14:00 (UTC+3:30)
	resFa := jalali.Format(tm, true)
	assert.Contains(t, resFa, "۱۴۰۵")
	assert.Contains(t, resFa, "۱۴:۰۰")

	resEn := jalali.Format(tm, false)
	assert.Contains(t, resEn, "2026/03/21")
	assert.Contains(t, resEn, "14:00")
}

func TestFormatStr(t *testing.T) {
	raw := "2026-03-21T10:30:00Z"
	res := jalali.FormatStr(raw, true)
	assert.Contains(t, res, "۱۴۰۵")
}
