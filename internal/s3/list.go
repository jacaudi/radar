package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"net/url"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// Object is one key in a listing.
type Object struct {
	Key          string
	LastModified time.Time
	Size         int64
}

type listPage struct {
	Truncated bool     `xml:"IsTruncated"`
	NextToken string   `xml:"NextContinuationToken"`
	Contents  []object `xml:"Contents"`
	Prefixes  []prefix `xml:"CommonPrefixes"`
}

type object struct {
	Key          string    `xml:"Key"`
	LastModified time.Time `xml:"LastModified"`
	Size         int64     `xml:"Size"`
}

type prefix struct {
	Prefix string `xml:"Prefix"`
}

// parseList decodes one ListObjectsV2 page.
func parseList(data []byte) (listPage, error) {
	var p listPage
	err := xml.Unmarshal(data, &p)
	return p, err
}

// List returns every object under prefix and, when delimiter is set, the
// common prefixes, following continuation tokens until the listing ends.
func (c *Client) List(ctx context.Context, prefix, delimiter string) ([]Object, []string, error) {
	var (
		objects  []Object
		prefixes []string
		token    string
	)
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		body, err := c.fetch(ctx, "/", q, maxListBody)
		if err != nil {
			return nil, nil, &scan.Error{Code: scan.Internal, Detail: listFailed, Err: err}
		}
		page, err := parseList(body)
		if err != nil {
			return nil, nil, &scan.Error{Code: scan.Internal, Detail: listFailed, Err: err}
		}
		for _, o := range page.Contents {
			objects = append(objects, Object(o))
		}
		for _, p := range page.Prefixes {
			prefixes = append(prefixes, p.Prefix)
		}
		if !page.Truncated {
			return objects, prefixes, nil
		}
		if page.NextToken == "" || page.NextToken == token {
			return nil, nil, &scan.Error{Code: scan.Internal, Detail: listFailed, Err: errors.New("s3 listing did not advance")}
		}
		token = page.NextToken
	}
}
