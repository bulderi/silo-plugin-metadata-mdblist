// Command plugin is the MDBList metadata provider for Silo.
//
// It is enrichment only. It never identifies an item: Search returns nothing,
// and GetMetadata works purely from the TMDB or IMDb ID (or TVDB ID for
// series) a higher-priority provider already resolved. Run it below a primary
// provider such as TMDB.
package main

import (
	"context"
	_ "embed"
	"errors"
	"math"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Silo-Server/silo-plugin-metadata-mdblist/provider"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
)

// version is set at build time via -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

type metadataServer struct {
	pluginv1.UnimplementedMetadataProviderServer
	client *provider.Client
}

// configure is the Runtime.Configure callback the SDK's runtime server passes
// the saved settings to. It only stores the API key: a missing key is not an
// error here, because the host must still be able to start the plugin, and
// GetMetadata reports it as FAILED_PRECONDITION instead.
func (s *metadataServer) configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	s.client.SetAPIKey(apiKeyFromConfig(entries))
	return nil
}

// Search always returns nothing. MDBList has a /search endpoint, but using it
// would put this plugin in competition with the primary provider for identity,
// which is exactly what an enrichment provider must not do. Returning an empty
// result rather than an error keeps the host's match logs clean.
func (s *metadataServer) Search(context.Context, *pluginv1.SearchMetadataRequest) (*pluginv1.SearchMetadataResponse, error) {
	return &pluginv1.SearchMetadataResponse{}, nil
}

func (s *metadataServer) GetMetadata(ctx context.Context, req *pluginv1.GetMetadataRequest) (*pluginv1.GetMetadataResponse, error) {
	result, err := s.client.GetMetadata(ctx, provider.Request{
		ExternalIDs: stringMapFromStruct(req.GetProviderIds()),
		ContentType: req.GetItemType(),
	})
	if err != nil {
		return nil, lookupStatus(err)
	}
	if result == nil {
		// An empty item, not an error: MDBList having nothing for a title is
		// the normal case for anything it has not indexed.
		return &pluginv1.GetMetadataResponse{}, nil
	}

	item, err := metadataItemFromResult(result, req.GetItemType())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode metadata item: %v", err)
	}
	return &pluginv1.GetMetadataResponse{Item: item}, nil
}

// lookupStatus maps a lookup failure to the gRPC status Silo reads it by. The
// statuses follow the host's contract for bulk enrichment providers: every
// status but INTERNAL means "MDBList cannot answer right now, ask again later",
// and INTERNAL means this one title's answer was unusable. A cancelled or
// expired caller context passes through for gRPC to map.
func lookupStatus(err error) error {
	var code codes.Code
	switch {
	case errors.Is(err, provider.ErrQuotaExhausted):
		code = codes.ResourceExhausted
	case errors.Is(err, provider.ErrNotConfigured):
		code = codes.FailedPrecondition
	case errors.Is(err, provider.ErrKeyRejected):
		code = codes.Unauthenticated
	case errors.Is(err, provider.ErrUnavailable):
		code = codes.Unavailable
	case errors.Is(err, provider.ErrUnusableAnswer):
		code = codes.Internal
	default:
		return err
	}
	return status.Error(code, err.Error())
}

// The remaining MetadataProvider RPCs exist because the host calls every
// method on every provider in a library's chain. MDBList has no data for any
// of them, so each answers empty and successfully; returning an error here
// would add a failure to every match and refresh in the host.

func (s *metadataServer) GetPersonDetail(context.Context, *pluginv1.GetPersonDetailRequest) (*pluginv1.GetPersonDetailResponse, error) {
	return &pluginv1.GetPersonDetailResponse{}, nil
}

func (s *metadataServer) GetSeasons(context.Context, *pluginv1.GetSeasonsRequest) (*pluginv1.GetSeasonsResponse, error) {
	return &pluginv1.GetSeasonsResponse{}, nil
}

func (s *metadataServer) GetEpisodes(context.Context, *pluginv1.GetEpisodesRequest) (*pluginv1.GetEpisodesResponse, error) {
	return &pluginv1.GetEpisodesResponse{}, nil
}

func (s *metadataServer) GetImages(context.Context, *pluginv1.GetImagesRequest) (*pluginv1.GetImagesResponse, error) {
	return &pluginv1.GetImagesResponse{}, nil
}

func (s *metadataServer) ResolveImageURL(context.Context, *pluginv1.ResolveImageURLRequest) (*pluginv1.ResolveImageURLResponse, error) {
	return &pluginv1.ResolveImageURLResponse{}, nil
}

func (s *metadataServer) ResolveImageURLs(context.Context, *pluginv1.ResolveImageURLsRequest) (*pluginv1.ResolveImageURLsResponse, error) {
	return &pluginv1.ResolveImageURLsResponse{}, nil
}

// main serves the plugin through the SDK's manifest bootstrap: it loads and
// validates the embedded manifest, stamps the build version and the binary's
// checksum, answers the "manifest" subcommand, and runs the SDK's Runtime
// server, which wires the host broker and hands saved settings to configure.
func main() {
	server := &metadataServer{client: newClient()}
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{MetadataProvider: server},
		runtime.WithConfigure(server.configure),
	)
}

// newClient builds the MDBList client with a User-Agent naming this build.
func newClient() *provider.Client {
	userAgent := "silo-plugin-metadata-mdblist"
	if version != "" {
		userAgent += "/" + version
	}
	return provider.NewClient(provider.WithUserAgent(userAgent))
}

// apiKeyFromConfig reads the "account" config entry declared in
// manifest.json's global_config_schema.
func apiKeyFromConfig(entries []*pluginv1.ConfigEntry) string {
	for _, entry := range entries {
		if entry == nil || entry.GetKey() != "account" || entry.GetValue() == nil {
			continue
		}
		if raw, ok := entry.GetValue().AsMap()["api_key"].(string); ok {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

// metadataItemFromResult builds the wire item. It sets no ProviderIds: this
// provider never identifies an item, and anything it put there would be merged
// into the item's durable identity set host side. Every other field is merged
// fill-empty, so it only lands where the primary provider left a blank.
func metadataItemFromResult(result *provider.Result, itemType string) (*pluginv1.MetadataItem, error) {
	ratings, err := ratingsStruct(result.Ratings, result.RatingSources)
	if err != nil {
		return nil, err
	}
	extra, err := metadataStruct(result)
	if err != nil {
		return nil, err
	}
	return &pluginv1.MetadataItem{
		ItemType:         itemType,
		ContentRating:    result.ContentRating,
		Ratings:          ratings,
		Metadata:         extra,
		Year:             positiveInt32(result.Year),
		ReleaseDate:      result.ReleaseDate,
		FirstAirDate:     result.FirstAirDate,
		Runtime:          positiveInt32(result.Runtime),
		OriginalLanguage: result.OriginalLanguage,
		Genres:           result.Genres,
		Status:           result.ShowStatus,
	}, nil
}

func positiveInt32(value int) int32 {
	if value <= 0 || value > math.MaxInt32 {
		return 0
	}
	return int32(value)
}

// metadataStruct carries what MetadataItem has no typed field for, in the
// free-form metadata Struct under keys the host reads and allow-lists.
//
// The Common Sense age advisory rides under "advisory_age" and
// "advisory_source"; typed proto fields remain a later additive option. The
// host also reads "keywords" from here, which this plugin never sends.
func metadataStruct(result *provider.Result) (*structpb.Struct, error) {
	values := make(map[string]any, 2)
	if result.AdvisoryAge > 0 {
		values["advisory_age"] = result.AdvisoryAge
		values["advisory_source"] = result.AdvisorySource
	}
	return structFromMap(values)
}

// ratingsStruct emits the four keys the host stores in typed columns, plus a
// "sources" object with the per-source ratings the plugin reports.
//
// The four flat keys keep their scales (imdb and tmdb 0-10, rt_critic and
// rt_audience 0-100). A zero is omitted: the host merges fill-empty, so an
// emitted zero would occupy the column without carrying a rating.
//
// "sources" maps a source name to {"score": 0-100, "votes": n}. The host keeps
// a name other than imdb and tmdb only if manifest.json declares it under
// rating_sources. Hosts that predate per-source storage read only
// number-valued keys and skip "sources", so it is safe to send to every host
// version.
func ratingsStruct(ratings provider.Ratings, sources map[string]provider.RatingSource) (*structpb.Struct, error) {
	values := make(map[string]any, 5)
	if ratings.IMDB > 0 {
		values[provider.RatingSourceIMDB] = ratings.IMDB
	}
	if ratings.TMDB > 0 {
		values[provider.RatingSourceTMDB] = ratings.TMDB
	}
	if ratings.RTCritic > 0 {
		values[provider.RatingSourceRTCritic] = ratings.RTCritic
	}
	if ratings.RTAudience > 0 {
		values[provider.RatingSourceRTAudience] = ratings.RTAudience
	}
	if len(sources) > 0 {
		perSource := make(map[string]any, len(sources))
		for name, source := range sources {
			entry := map[string]any{"score": source.Score}
			if source.Votes > 0 {
				entry["votes"] = float64(source.Votes)
			}
			perSource[name] = entry
		}
		values["sources"] = perSource
	}
	return structFromMap(values)
}

// stringMapFromStruct extracts string-valued external IDs from the wire Struct.
// Key normalization lives in provider.Client.GetMetadata.
func stringMapFromStruct(value *structpb.Struct) map[string]string {
	result := make(map[string]string)
	if value == nil {
		return result
	}
	for key, raw := range value.AsMap() {
		text, ok := raw.(string)
		if !ok || text == "" {
			continue
		}
		result[key] = text
	}
	return result
}

func structFromMap(value map[string]any) (*structpb.Struct, error) {
	if len(value) == 0 {
		return nil, nil
	}
	return structpb.NewStruct(value)
}
