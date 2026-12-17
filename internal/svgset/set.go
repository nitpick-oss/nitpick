package svgset

// Version names the directory the set is published under. A new drawing of an
// existing name goes in a new version, never over the old one: comments already
// posted link to the old address and must keep showing what they showed.
const Version = "v1"

// Spec is one image in the set.
type Spec struct {
	// Name is the file name without its extension.
	Name string

	// Brief says what the image shows and how big it is, in the words the
	// model is given.
	Brief string
}

// Specs is the set, in the order it is generated. Per-review numbers are not
// drawn into any of them: a file that never changes is what lets it be cached
// and linked from old comments, so a count goes in the text beside the image.
var Specs = []Spec{
	{"severity-critical", "A severity badge, 88 by 24, reading CRITICAL on a deep red rounded rectangle."},
	{"severity-error", "A severity badge, 88 by 24, reading ERROR on an orange rounded rectangle."},
	{"severity-warning", "A severity badge, 88 by 24, reading WARNING on an amber rounded rectangle, with a small white-filled triangle holding an exclamation mark at the left, as the other severity badges have an icon there."},
	{"severity-info", "A severity badge, 88 by 24, reading INFO on a blue rounded rectangle."},
	{"severity-nit", "A severity badge, 88 by 24, reading NIT on a grey rounded rectangle."},
	{"banner", "A header banner, 720 by 96, for the top of a review summary: the word nitpick in a calm, " +
		"precise lettering beside a small magnifying-glass mark."},
	{"clean", "A small status mark, 48 by 48: a check inside a circle, for a review that found nothing."},
	{"incomplete", "A small status mark, 48 by 48: a circle with a dash, for a review that could not read every file."},
	{"risk-low", "A merge risk card, 560 by 112: dark slate surface with a green gauge and segmented four-tier meter showing Low Risk."},
	{"risk-moderate", "A merge risk card, 560 by 112: dark slate surface with an amber gauge and segmented four-tier meter showing Moderate Risk."},
	{"risk-high", "A merge risk card, 560 by 112: dark slate surface with an orange gauge and segmented four-tier meter showing High Risk."},
	{"risk-critical", "A merge risk card, 560 by 112: dark slate surface with a red gauge and segmented four-tier meter showing Critical Risk."},
	{"risk-incomplete", "A merge risk card, 560 by 112: dark slate surface with a dashed slate gauge indicating Incomplete Coverage."},
}
