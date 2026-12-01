package s3

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestListParsesAndPaginates(t *testing.T) {
	var tokens []string
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		tokens = append(tokens, q.Get("continuation-token"))
		if q.Get("prefix") != "2026/11/29/KTLX/" || q.Get("delimiter") != "/" {
			t.Errorf("query = %v", q)
		}
		if q.Get("continuation-token") == "" {
			_, _ = fmt.Fprint(w, `<?xml version="1.0"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
<IsTruncated>true</IsTruncated><NextContinuationToken>tok2</NextContinuationToken>
<Contents><Key>a</Key><LastModified>2026-11-29T01:02:03.000Z</LastModified><Size>10</Size></Contents>
<CommonPrefixes><Prefix>p1/</Prefix></CommonPrefixes></ListBucketResult>`)
			return
		}
		_, _ = fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>
<Contents><Key>b</Key><LastModified>2026-11-29T01:05:03.000Z</LastModified><Size>20</Size></Contents>
<CommonPrefixes><Prefix>p2/</Prefix></CommonPrefixes></ListBucketResult>`)
	}))
	objs, prefixes, err := c.List(t.Context(), "2026/11/29/KTLX/", "/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tokens) != 2 || tokens[1] != "tok2" {
		t.Errorf("tokens = %q", tokens)
	}
	want := []Object{
		{Key: "a", LastModified: time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC), Size: 10},
		{Key: "b", LastModified: time.Date(2026, 11, 29, 1, 5, 3, 0, time.UTC), Size: 20},
	}
	if len(objs) != 2 || objs[0] != want[0] || objs[1] != want[1] {
		t.Errorf("objects = %+v", objs)
	}
	if len(prefixes) != 2 || prefixes[0] != "p1/" || prefixes[1] != "p2/" {
		t.Errorf("prefixes = %q", prefixes)
	}
}

func FuzzListXML(f *testing.F) {
	f.Add([]byte(`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>t</NextContinuationToken><Contents><Key>a</Key><LastModified>2026-11-29T01:02:03.000Z</LastModified><Size>1</Size></Contents><CommonPrefixes><Prefix>p/</Prefix></CommonPrefixes></ListBucketResult>`))
	f.Add([]byte(`<Error><Code>SlowDown</Code></Error>`))
	f.Add([]byte(`<ListBucketResult><Contents><Size>x</Size>`))
	f.Add([]byte(``))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseList(data)
		_, _ = errorCode(data)
	})
}
