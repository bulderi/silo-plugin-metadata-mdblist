package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
)

// controlEnvelope carries the fields that classify a response: whether MDBList
// reported an error, explicitly answered unknown, or returned the wrong media
// type. Decoding it strictly before mediaResponse ensures an earlier mistyped
// data field can never mask a mistyped control field, and lets non-array batch
// error responses be inspected without decoding title fields.
type controlEnvelope struct {
	// Type is "movie" or "show". It is checked against the route the lookup
	// used so a mis-typed external ID cannot attach a show's ratings and
	// certification to a movie.
	Type string `json:"type"`

	// Error and Response appear instead of a body when MDBList rejects the
	// request — most often an exhausted daily quota. Both are absent on
	// success, so a non-empty Error or an explicit false Response means
	// "no data", never "this title has no ratings".
	Error    string `json:"error"`
	Response *bool  `json:"response"`
}

func decodeControl(data []byte) (controlEnvelope, error) {
	var control controlEnvelope
	if err := json.Unmarshal(data, &control); err != nil {
		return controlEnvelope{}, err
	}
	return control, nil
}

// mediaResponse is the body of GET /{media_provider}/{media_type}/{media_id}
// and one element of the batch endpoint's array. It mirrors
// testdata/movie_jaws.json and declares only the fields the plugin maps or
// needs: title, overview, artwork, trailer, streams and watch providers belong
// to the primary provider and are ignored on decode.
type mediaResponse struct {
	controlEnvelope

	// IDs correlates a batch answer with the ID it was requested by. It is
	// read for nothing else: the plugin never returns identity to the host.
	IDs mediaIDs `json:"ids"`

	Ratings       []ratingEntry `json:"ratings"`
	Certification string        `json:"certification"`
	// Score is MDBList's own 0-100 aggregate of the ratings above.
	Score *float64 `json:"score"`

	// Commonsense is true when AgeRating came from Common Sense Media.
	Commonsense bool `json:"commonsense"`
	// AgeRating is a minimum age in years. Null for titles MDBList has no
	// advisory for, so it is a pointer rather than a plain int.
	AgeRating *int `json:"age_rating"`

	// Descriptive fields the host merges fill-empty, so they only land where
	// the primary provider left a blank.
	Year     int       `json:"year"`
	Released string    `json:"released"`
	Runtime  int       `json:"runtime"`
	Language string    `json:"language"`
	Status   string    `json:"status"`
	Genres   labelList `json:"genres"`
}

// decodeMedia decodes one title. Control fields ("error", "response", "type")
// and object syntax are decoded strictly first so a failure or mismatched
// record is never masked by a mistyped data field earlier in the JSON. Data
// fields of an unexpected type are left at their zero value instead of
// discarding the title.
func decodeMedia(data []byte, label string) (*mediaResponse, error) {
	control, err := decodeControl(data)
	if err != nil {
		return nil, err
	}

	var decoded mediaResponse
	err = json.Unmarshal(data, &decoded)
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		log.Printf("mdblist: %s: ignoring a mistyped field: %v", label, err)
		decoded.controlEnvelope = control
		return &decoded, nil
	}
	if err != nil {
		return nil, err
	}
	return &decoded, nil
}

// mediaIDs is the response's "ids" object. MDBList types imdb as a string and
// tmdb and tvdb as numbers (null when unknown), so both numeric IDs are decoded
// leniently through the same canonicalization lookupID uses.
type mediaIDs struct {
	IMDB string     `json:"imdb"`
	TMDB flexibleID `json:"tmdb"`
	TVDB flexibleID `json:"tvdb"`
}

// flexibleID accepts a JSON number or string and keeps its canonical positive
// decimal text via normalizeNumericID.
type flexibleID string

func (id *flexibleID) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("null")) {
		*id = ""
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*id = flexibleID(normalizeNumericID(text))
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err == nil {
		*id = flexibleID(normalizeNumericID(number.String()))
		return nil
	}
	// An unexpected shape here must not discard an otherwise good body:
	// the ID is only used to correlate batch answers.
	*id = ""
	return nil
}

// labelList decodes a list of names that MDBList may send either as plain
// strings or as objects carrying the name under "title" or "name". The live
// API sends genres as {"id", "title"} objects; plain strings are accepted too,
// and anything else is dropped rather than failing the whole body.
type labelList []string

func (l *labelList) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		*l = nil
		return nil //nolint:nilerr // lenient decode: ignore non-array shapes instead of failing the body
	}

	labels := make([]string, 0, len(raw))
	for _, entry := range raw {
		var text string
		if err := json.Unmarshal(entry, &text); err == nil {
			labels = append(labels, text)
			continue
		}
		var object struct {
			Title string `json:"title"`
			Name  string `json:"name"`
		}
		if err := json.Unmarshal(entry, &object); err == nil {
			if object.Title != "" {
				labels = append(labels, object.Title)
			} else {
				labels = append(labels, object.Name)
			}
		}
	}
	*l = labels
	return nil
}

// ratingEntry is one element of "ratings". Value is on the source's own scale
// and Score is MDBList's 0-100 normalisation; either or both can be null when
// the source has not rated the title. The entry's "url" field is deliberately
// absent here: MDBList types it as a string for some sources and a number for
// others, and the plugin has no use for it.
type ratingEntry struct {
	Source string   `json:"source"`
	Value  *float64 `json:"value"`
	Score  *float64 `json:"score"`
	Votes  *float64 `json:"votes"`
}
