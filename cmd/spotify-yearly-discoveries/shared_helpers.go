package main

import (
	"strings"

	"github.com/zmb3/spotify/v2"
)

const pageLimit = 100

// trackIsFromYear reports whether the track's album was released in yr.
// It uses HasPrefix so "2025" matches "2025-03-15" but not, say, "12025".
// Returns false for non-track items (e.g. episodes) where Track.Track is nil.
func trackIsFromYear(item spotify.PlaylistItem, yr string) bool {
	if item.Track.Track == nil {
		return false
	}
	return strings.HasPrefix(item.Track.Track.Album.ReleaseDate, yr)
}

func removeDuplicateValues(slice []spotify.ID) []spotify.ID {
	keys := make(map[spotify.ID]struct{})
	list := []spotify.ID{}
	for _, entry := range slice {
		if _, value := keys[entry]; !value {
			keys[entry] = struct{}{}
			list = append(list, entry)
		}
	}
	return list
}
