package app

import "strconv"

// formatBytes uses zashboard's decimal prettyBytesHelper notation for totals.
func formatBytes(value int64) string {
	return formatByteCount(value, 1000, []string{"B", "kB", "MB", "GB", "TB", "PB"})
}

func formatQuotaBytes(value int64) string {
	return formatByteCount(value, 1024, []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"})
}

func formatByteCount(value int64, base float64, units []string) string {
	if value <= 0 {
		return "0 B"
	}
	scaled := float64(value)
	index := 0
	for scaled >= base && index < len(units)-1 {
		scaled /= base
		index++
	}
	digits := 1
	if index == 0 {
		digits = 0
	}
	return strconv.FormatFloat(scaled, 'f', digits, 64) + " " + units[index]
}

// formatRate uses zashboard's prettySpeedHelper notation: rates under 1 kB/s
// are rendered as fractional kB, while larger ones use decimal byte units.
func formatRate(value int64) string {
	if value <= 0 {
		return "0.0 kB"
	}
	if value < 1000 {
		return strconv.FormatFloat(float64(value)/1000, 'f', 1, 64) + " kB"
	}
	return formatBytes(value)
}
