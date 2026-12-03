package funfacts

import (
	"fmt"
	"time"

	"github.com/dpeterka/history-slackbot/internal/rotation"
)

// monthContext gives the generator a seasonal anchor (northern hemisphere,
// matching the bot's America/New_York schedule).
var monthContext = [12]string{
	"deep winter: freezing temperatures, short days, post-holiday slump",
	"late winter: cold and grey, spring feels very far away",
	"early spring: thawing, mud season, seed-starting time, clocks changing",
	"spring: things greening up, rain, first warm weekends",
	"late spring: planting season, camping season starting, allergies",
	"early summer: long days, heat arriving, holiday weekends and road trips",
	"high summer: heat waves, bugs, peak camping and pool/hot tub season",
	"late summer: hot and humid, harvest ramping up, back-to-school looming",
	"early autumn: cooling off, harvest, first frost approaching, fall colors",
	"autumn: crisp mornings, early dark, last camping trips, first frosts",
	"late autumn: bare trees, cold snaps, holiday season approaching",
	"early winter: cold and dark, holiday season, year-end wrap-up",
}

// angles are topic prompts per pack. One is picked per day via the stateless
// no-repeat rotation, so consecutive generated items explore different ground
// instead of converging on the model's favorite themes.
var angles = map[string][]string{
	"emo": {
		"meetings that could have been emails", "the inbox that never reaches zero", "Monday mornings",
		"coffee as a personality", "deadlines and the passage of time", "small talk in the kitchen",
		"video call etiquette and its failures", "the gap between job titles and actual work",
		"commuting or the lack of it", "weekends disappearing", "productivity advice",
		"the mystery of shared fridge contents", "being 'circling back' on things", "the sunk-cost fallacy of long projects",
	},
	"blobby": {
		"a disastrous public appearance", "a clash with a household appliance", "Mr Blobby and food",
		"a transport mishap", "a charity event gone sideways", "Mr Blobby and the law",
		"Mr Blobby's fashion choices", "a celebrity encounter", "Mr Blobby's home life",
		"a sporting event", "Mr Blobby and technology", "a holiday or festive mishap",
	},
	"joke": {
		"animals", "food", "technology and computers", "occupations", "weather",
		"school and education", "music", "money", "sports", "travel", "furniture and tools",
		"science", "the sea", "farm life",
	},
	"camping": {
		"campsite cooking", "sleeping comfort", "staying dry", "campfire technique", "navigation",
		"kids or newbies on a trip", "water and hygiene", "cold-weather camping", "bugs",
		"packing and weight", "leave-no-trace etiquette", "campground neighbors", "car camping logistics",
		"hammocks and alternatives to tents", "first aid and blisters",
	},
	"hottub": {
		"water chemistry (pH and alkalinity)", "sanitizer and shocking", "filter cleaning", "winterizing and cold weather use",
		"draining and refilling", "cover care", "foaming and cloudy water", "energy costs", "safe soaking temperature and time",
		"jets and pumps maintenance", "keeping the shell and surround clean", "test strips versus drops",
	},
	"gardening": {
		"seed starting", "hydroponic nutrient management", "pest control without chemicals", "soil health and compost",
		"watering mistakes", "pruning", "growing tomatoes", "growing herbs", "light and grow lamps",
		"companion planting", "succession planting", "overwintering and season extension", "pollination", "harvest timing",
	},
	"printing3d": {
		"bed adhesion", "first-layer calibration", "stringing and retraction", "filament storage and drying",
		"choosing infill and wall counts", "print orientation for strength", "supports and overhangs",
		"nozzle maintenance and clogs", "slicer settings", "designing for printability", "tolerances and fit",
		"post-processing and sanding", "dealing with warping", "resin versus filament",
	},
	"foodtakes": {
		"breakfast", "pizza", "sandwiches", "condiments", "drinks", "dessert", "kitchen habits and tools",
		"restaurant behavior", "snacks", "cooking techniques", "grocery shopping", "leftovers", "regional food rivalries",
		"what counts as a meal",
	},
}

// dateFromSeed converts a YYYYMMDD seed (0 = today) into a time.
func dateFromSeed(seed int) time.Time {
	if seed == 0 {
		return time.Now()
	}
	return time.Date(seed/10000, time.Month((seed/100)%100), seed%100, 12, 0, 0, 0, time.UTC)
}

// GenerationHints returns the extra prompt context for a fresh item: today's
// date and season (so tips and jokes can be seasonal when relevant) and a
// rotating topic angle (so generated items don't converge on the same themes).
func GenerationHints(packType string, seed int) string {
	date := dateFromSeed(seed)
	if seed == 0 {
		seed = date.Year()*10000 + int(date.Month())*100 + date.Day()
	}

	hints := fmt.Sprintf("Today is %s. Season: %s. Only reference the season or date if it genuinely fits the content; never force it.",
		date.Format("Monday, January 2"), monthContext[int(date.Month())-1])

	if list := angles[packType]; len(list) > 0 {
		hints += fmt.Sprintf("\nTopic angle for today's item: %s.", list[rotation.PickIndex(len(list), seed)])
	}
	return hints
}
