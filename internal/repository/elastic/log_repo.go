// Package elastic acts as a repository for elasticsearch
package elastic

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"

	"github.com/anuraghagawane/luma/internal/domain"
	"github.com/elastic/elastic-transport-go/v8/elastictransport"
	"github.com/elastic/go-elasticsearch/v9"
	"github.com/elastic/go-elasticsearch/v9/typedapi/esdsl"
	"github.com/elastic/go-elasticsearch/v9/typedapi/types"
	"github.com/elastic/go-elasticsearch/v9/typedapi/types/enums/operationtype"
	"github.com/elastic/go-elasticsearch/v9/typedapi/types/enums/sortorder"
)

// Maximum allowed limit for ES _id
const maxESIDBytes int = 512

type LogRepo struct {
	client *elasticsearch.TypedClient
	index  string
}

func NewLogRepo(addresses []string, index string) (*LogRepo, error) {
	client, err := elasticsearch.NewTyped(
		elasticsearch.WithAddresses(addresses...),
		elasticsearch.WithTransportOptions(
			elastictransport.WithTransport(&http.Transport{
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: true, // Disables TLS certificate validation
				},
			}),
			elastictransport.WithDisableRetry(),
		),
	)
	if err != nil {
		return nil, err
	}

	// create index if not present
	exists, err := client.Indices.Exists(index).Do(context.Background())
	if err != nil {
		return nil, fmt.Errorf("exists check failed: %w", err)
	}
	if !exists {
		_, err = client.Indices.Create(index).Mappings(
			esdsl.NewTypeMapping().AddProperty("eventid", esdsl.NewKeywordProperty()).AddProperty("tenant", esdsl.NewKeywordProperty()).AddProperty("service", esdsl.NewKeywordProperty()).AddProperty("host", esdsl.NewKeywordProperty()).AddProperty("message", esdsl.NewTextProperty()).AddProperty("timestamp", esdsl.NewDateProperty()).AddProperty("loglevel", esdsl.NewKeywordProperty())).Do(context.Background())
		if err != nil {
			log.Fatal("Failed to create index", err)
			return nil, fmt.Errorf("failed to create index: %w", err)
		}
	}

	return &LogRepo{client, index}, nil
}

func (r *LogRepo) Index(ctx context.Context, id string, document domain.Log) error {
	_, err := r.client.Index(r.index).Id(id).Document(document).Do(ctx)
	if err != nil {
		return convertESErrorToDomain(err)
	}
	return nil
}

func (r *LogRepo) BulkIndex(ctx context.Context, documents []domain.Log) ([]domain.BulkItemResult, error) {
	if len(documents) == 0 {
		return []domain.BulkItemResult{}, nil
	}
	bulk := r.client.Bulk()

	bulkResult := make([]domain.BulkItemResult, len(documents))
	sent := make([]int, 0, len(documents))
	for i, document := range documents {
		if err := validateForIndex(document); err != nil {
			bulkResult[i].Index = i
			bulkResult[i].Err = err
			continue
		}
		if err := bulk.IndexOp(types.IndexOperation{
			Index_: &r.index,
			Id_:    &document.EventID,
		}, document); err != nil {
			// this cannot fail, still returning whole error for safety
			return nil, fmt.Errorf("failed to insert in bulk: %w", err)
		}

		sent = append(sent, i)
	}

	if len(sent) == 0 {
		return bulkResult, nil
	}

	res, err := bulk.Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("bulk index: %w", convertESErrorToDomain(err))
	}

	if len(res.Items) != len(sent) {
		return nil, fmt.Errorf("index count does not match the document count, Indexed: %d, Provided: %d", len(res.Items), len(sent))
	}

	for j, item := range res.Items {
		itemRes, ok := item[operationtype.Index]
		i := sent[j]
		if !ok {
			bulkResult[i] = domain.BulkItemResult{
				Index: i,
				Err: &domain.LogError{
					Type:    domain.ErrorTypeRetryable,
					Message: fmt.Sprintf("bulk response item %d has no %q result", i, operationtype.Index),
				},
			}
			continue
		}
		bulkResult[i] = domain.BulkItemResult{
			Index: i,
			Err:   itemError(itemRes),
		}
	}
	return bulkResult, nil
}

func validateForIndex(doc domain.Log) error {
	if len(doc.EventID) > maxESIDBytes {
		return &domain.LogError{
			Type:    domain.ErrorTypePermanent,
			Message: fmt.Sprintf("error: event id is %d bytes, max %d", len(doc.EventID), maxESIDBytes),
		}
	}
	return nil
}

func itemError(ri types.ResponseItem) error {
	if ri.Status >= 200 && ri.Status < 300 {
		return nil
	}

	msg := fmt.Sprintf("bulk item failed with status %d", ri.Status)
	if ri.Error != nil {
		msg = ri.Error.Type
		if ri.Error.Reason != nil {
			msg += ": " + *ri.Error.Reason
		}
	}

	return &domain.LogError{
		Type:    classifyStatus(ri.Status),
		Code:    ri.Status,
		Message: msg,
	}
}

func classifyStatus(status int) domain.ErrorType {
	switch {
	case status == http.StatusTooManyRequests, status >= 500:
		return domain.ErrorTypeRetryable
	case status >= 400:
		return domain.ErrorTypePermanent
	default:
		return domain.ErrorTypeRetryable
	}
}

func convertESErrorToDomain(err error) error {
	var apiErr *types.ElasticsearchError
	if errors.As(err, &apiErr) {
		return &domain.LogError{
			Type:    classifyStatus(apiErr.Status),
			Message: err.Error(),
			Code:    apiErr.Status,
		}
	}

	var netErr net.Error

	if errors.As(err, &netErr) && netErr.Timeout() {
		return &domain.LogError{
			Type:    domain.ErrorTypeRetryable,
			Message: err.Error(),
		}
	}

	return &domain.LogError{
		Type:    domain.ErrorTypeRetryable,
		Message: err.Error(),
	}
}

type cursorData struct {
	PitID       string             `json:"pit_id"`
	SearchAfter []types.FieldValue `json:"search_after,omitempty"`
}

func (r *LogRepo) Query(ctx context.Context, logQuery domain.LogQuery) (*domain.QueryResponse, error) {
	filters := []types.QueryVariant{
		esdsl.NewTermQuery("tenant", esdsl.NewFieldValue().String(logQuery.Tenant)),
		esdsl.NewDateRangeQuery("timestamp").
			Gte(strconv.FormatInt(logQuery.From, 10)).
			Lte(strconv.FormatInt(logQuery.To, 10)),
	}

	if logQuery.LogLevel != "" {
		filters = append(filters, esdsl.NewTermQuery("loglevel", esdsl.NewFieldValue().String(string(logQuery.LogLevel))))
	}

	if logQuery.Service != "" {
		filters = append(filters, esdsl.NewTermQuery("service", esdsl.NewFieldValue().String(logQuery.Service)))
	}

	if logQuery.Keyword != "" {
		filters = append(filters, esdsl.NewMatchQuery("message", logQuery.Keyword))
	}

	var cursor cursorData
	if logQuery.Cursor != "" {
		if err := decodeCursor(logQuery.Cursor, &cursor); err != nil {
			log.Println("Failed to decode cursor", err)
			return nil, err
		}
	} else {
		pit, err := r.client.OpenPointInTime(r.index).KeepAlive("5m").Do(ctx)
		if err != nil {
			log.Println("Failed to created pit", err)
			return nil, err
		}
		cursor.PitID = pit.Id
	}

	req := r.client.Search().Query(esdsl.NewBoolQuery().Filter(filters...)).Pit(esdsl.NewPointInTimeReference().Id(cursor.PitID).KeepAlive(esdsl.NewDuration().String("5m"))).Sort(esdsl.NewSortOptions().AddSortOption("timestamp", esdsl.NewFieldSort(sortorder.Asc)), esdsl.NewSortOptions().AddSortOption("_shard_doc", esdsl.NewFieldSort(sortorder.Asc))).Size(int(logQuery.Limit))

	if len(cursor.SearchAfter) > 0 {
		req = req.SearchAfterValues(cursor.SearchAfter)
	}

	res, err := req.Do(ctx)
	if err != nil {
		log.Println("Failed to search", err)
		return nil, err
	}

	foundLogs := []domain.Log{}

	for _, rawLog := range res.Hits.Hits {
		var formattedLog domain.Log
		err := json.Unmarshal(rawLog.Source_, &formattedLog)
		if err != nil {
			log.Printf("Failed to unmarshal es response: %v", err)
			return nil, err
		}
		foundLogs = append(foundLogs, formattedLog)
	}

	nextCursor := cursorData{PitID: cursor.PitID}

	if len(res.Hits.Hits) > 0 {
		nextCursor.SearchAfter = res.Hits.Hits[len(res.Hits.Hits)-1].Sort
	}
	if res.PitId != nil {
		nextCursor.PitID = *res.PitId // ES may rotate the pit id — always carry the latest forward
	}

	var encodedCursor *string
	if len(res.Hits.Hits) > 0 {
		encodedCursor, err = encodeCursor(nextCursor)
	} else {
		encodedCursor = nil
		_, _ = r.client.ClosePointInTime().Id(nextCursor.PitID).Do(ctx)
	}
	if err != nil {
		return nil, err
	}

	return &domain.QueryResponse{Cursor: encodedCursor, Logs: foundLogs}, nil
}

func encodeCursor(c cursorData) (*string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}

	encoded := base64.StdEncoding.EncodeToString(b)

	return &encoded, nil
}

func decodeCursor(s string, c *cursorData) error {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}

	return json.Unmarshal(b, c)
}

func (r *LogRepo) DeleteIndex(ctx context.Context, index string) error {
	_, err := r.client.Indices.Delete(index).Do(ctx)
	if err != nil {
		return fmt.Errorf("failed to delete index: %w", err)
	}

	return nil
}
