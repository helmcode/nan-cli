package tools

import "slices"

// syncFigure brings obj[key] in line with known, the figure the platform
// reports (0 is unknown). A missing key is filled in; a value one of written
// lists as this CLI's own is replaced; anything else, a value the member set
// included, stays. It says whether it changed anything.
func syncFigure(obj map[string]any, key string, known int, written []int) bool {
	return fillFigure(obj, key, known) || updateWrittenFigure(obj, key, known, written)
}

// updateWrittenFigure replaces obj[key] with known when known is reported
// (above 0), differs, and the value there is one of written, the figures this
// CLI wrote earlier. It says whether it changed anything.
func updateWrittenFigure(obj map[string]any, key string, known int, written []int) bool {
	v, ok := obj[key].(float64)
	if !ok || known <= 0 || v != float64(int(v)) || int(v) == known || !slices.Contains(written, int(v)) {
		return false
	}
	obj[key] = known
	return true
}

// fillFigure sets obj[key] to known when the key is missing and known is
// reported (above 0). It says whether it changed anything.
func fillFigure(obj map[string]any, key string, known int) bool {
	if _, present := obj[key]; present || known <= 0 {
		return false
	}
	obj[key] = known
	return true
}
