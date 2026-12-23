package main

import (
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
)

func BenchmarkEncodeItem(b *testing.B) {
	result := &provider.Result{
		ContentRating:  "PG",
		Ratings:        provider.Ratings{IMDB: 8.1, TMDB: 7.6, RTCritic: 97, RTAudience: 90},
		RatingSources:  map[string]provider.RatingSource{},
		Year:           1975,
		Genres:         []string{"Adventure", "Horror", "Thriller"},
		AdvisoryAge:    13,
		AdvisorySource: provider.AdvisorySourceCommonSense,
	}
	for _, key := range provider.RatingSourceKeys() {
		result.RatingSources[key] = provider.RatingSource{Score: 81, Votes: 1000}
	}
	b.ReportAllocs()
	for b.Loop() {
		if metadataItemFromResult(result, "movie").GetRatings() == nil {
			b.Fatal("ratings lost")
		}
	}
}

func BenchmarkReadProviderIDs(b *testing.B) {
	ids, err := structpb.NewStruct(map[string]any{"tmdb": "578", "imdb": "tt0073195", "tvdb": "81189"})
	if err != nil {
		b.Fatal(err)
	}
	request := &pluginv1.GetMetadataRequest{ProviderIds: ids}
	b.ReportAllocs()
	for b.Loop() {
		if len(stringMapFromStruct(request.GetProviderIds())) != 3 {
			b.Fatal("IDs lost")
		}
	}
}
