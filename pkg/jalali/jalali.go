package jalali

import (
	"fmt"
	"strings"
	"time"
)

// TehranLocation is the official standard Iran timezone (+03:30)
var TehranLocation = time.FixedZone("Asia/Tehran", 3*3600+1800)

// PersianMonthNames provides Solar Hijri month names in Persian
var PersianMonthNames = []string{
	"فروردین", "اردیبهشت", "خرداد",
	"تیر", "مرداد", "شهریور",
	"مهر", "آبان", "آذر",
	"دی", "بهمن", "اسفند",
}

// GregorianToJalali accurately converts Gregorian (gy, gm, gd) to Jalali (jy, jm, jd)
func GregorianToJalali(gy, gm, gd int) (int, int, int) {
	gDaysInMonth := [12]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	jDaysInMonth := [12]int{31, 31, 31, 31, 31, 31, 30, 30, 30, 30, 30, 29}

	gy -= 1600
	gm -= 1
	gd -= 1

	gDayNo := 365*gy + (gy+3)/4 - (gy+99)/100 + (gy+399)/400
	for i := 0; i < gm; i++ {
		gDayNo += gDaysInMonth[i]
	}
	if gm > 1 && ((gy%4 == 0 && gy%100 != 0) || (gy%400 == 0)) {
		gDayNo++
	}
	gDayNo += gd

	jDayNo := gDayNo - 79
	jNp := jDayNo / 12053
	jDayNo %= 12053

	jy := 979 + 33*jNp + 4*(jDayNo/1461)
	jDayNo %= 1461

	if jDayNo >= 366 {
		jy += (jDayNo - 1) / 365
		jDayNo = (jDayNo - 1) % 365
	}

	jm := 0
	for i := 0; i < 11 && jDayNo >= jDaysInMonth[i]; i++ {
		jDayNo -= jDaysInMonth[i]
		jm++
	}
	jd := jDayNo + 1
	jm += 1

	return jy, jm, jd
}

// ToPersianDigits converts ASCII digits 0-9 to Persian digits ۰-۹
func ToPersianDigits(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r - '0' + '۰')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Format formats a time.Time into Jalali or Gregorian based on isPersian flag
func Format(t time.Time, isPersian bool) string {
	if t.IsZero() {
		return ""
	}
	inTehran := t.In(TehranLocation)
	if !isPersian {
		return inTehran.Format("2006/01/02 15:04")
	}

	gy, gm, gd := inTehran.Date()
	jy, jm, jd := GregorianToJalali(gy, int(gm), gd)
	hour, min := inTehran.Hour(), inTehran.Minute()

	s := fmt.Sprintf("%04d/%02d/%02d %02d:%02d", jy, jm, jd, hour, min)
	return ToPersianDigits(s)
}

// FormatDateOnly formats only the date portion (YYYY/MM/DD)
func FormatDateOnly(t time.Time, isPersian bool) string {
	if t.IsZero() {
		return ""
	}
	inTehran := t.In(TehranLocation)
	if !isPersian {
		return inTehran.Format("2006/01/02")
	}
	gy, gm, gd := inTehran.Date()
	jy, jm, jd := GregorianToJalali(gy, int(gm), gd)
	return ToPersianDigits(fmt.Sprintf("%04d/%02d/%02d", jy, jm, jd))
}

// FormatStr parses various standard datetime strings and outputs the localized Jalali/Gregorian string
func FormatStr(raw string, isPersian bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05.999999999 +0000 UTC",
		"2006-01-02 15:04:05",
		"2006/01/02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}

	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return Format(t, isPersian)
		}
	}

	return raw
}
