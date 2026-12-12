// SPDX-License-Identifier: GPL-3.0-or-later

package wanted

// Held is the episodes one gate holds back, as ranges.
type Held struct {
	Gate   string `json:"gate"`
	Reason string `json:"reason"`
	Ranges string `json:"ranges"`
}

// Item is the missing and the held episodes of one series.
type Item struct {
	SeriesID int64  `json:"series_id"`
	Series   string `json:"series"`
	// Episodes is the number of wanted episodes, Ranges the same as "1-3, 5".
	Episodes int    `json:"episodes"`
	Ranges   string `json:"ranges"`
	Held     []Held `json:"held"`
}
