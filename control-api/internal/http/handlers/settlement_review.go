package handlers

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

const invalidLogProject = "invalid project_id"

type reviewItem struct {
	LegacyClaim        *submittedEvidence `json:"legacy_claim,omitempty"`
	ReportedRouteID    *uuid.UUID         `json:"reported_route_id,omitempty"`
	Submitted          *submittedEvidence `json:"submitted,omitempty"`
	ID                 uuid.UUID          `json:"id"`
	ProjectID          uuid.UUID          `json:"project_id"`
	RequestID          string             `json:"request_id"`
	CreatedAt          time.Time          `json:"created_at"`
	State              string             `json:"settlement_state"`
	Reason             string             `json:"reason"`
	UpstreamStatusCode *int32             `json:"upstream_status_code,omitempty"`
	FinalStatusCode    *int32             `json:"final_status_code,omitempty"`
	Settlement         *transferReceipt   `json:"settlement,omitempty"`
	AmountUSD          *string            `json:"amount_usd,omitempty"`
}

// ListSettlementReview exposes evidence gaps and paid delivery failures.
// @Summary     List payment and delivery exceptions for a project
// @Tags        request-logs
// @Produce     json
// @Param       project_id query string true "Project ID"
// @Param       limit query int false "Rows per page, 1 to 200"
// @Param       offset query int false "Rows to skip"
// @Success     200 {array} reviewItem
// @Failure     400 {object} errorResponse
// @Failure     401 {object} errorResponse
// @Failure     403 {object} errorResponse
// @Security    BearerAuth
// @Router      /api/v1/request-logs/reconciliation [get]
func (h *Handler) ListSettlementReview(c *gin.Context) {
	const maxLimit = 200
	project, err := uuid.Parse(c.Query("project_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, errorResponse{Error: invalidLogProject})
		return
	}
	if !h.requireProjectOwner(c, project) {
		return
	}
	limit, err := strconv.ParseInt(c.DefaultQuery("limit", "50"), 10, 32)
	if err != nil || limit < 1 || limit > maxLimit {
		c.JSON(http.StatusBadRequest, errorResponse{Error: "invalid limit"})
		return
	}
	skip, err := strconv.ParseInt(c.DefaultQuery("offset", "0"), 10, 32)
	if err != nil || skip < 0 {
		c.JSON(http.StatusBadRequest, errorResponse{Error: "invalid offset"})
		return
	}
	rows, err := h.q.ListSettlementReview(c.Request.Context(), postgres.ListSettlementReviewParams{
		ProjectID: project, SkipRows: int32(skip), PageSize: int32(limit),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, errorResponse{Error: "unable to read exceptions"})
		return
	}
	result := make([]reviewItem, len(rows))
	for i := range rows {
		row := &rows[i]
		result[i] = reviewItem{
			ReportedRouteID: row.ReportedRouteID, Submitted: submitted(row.SubmittedEvidence), LegacyClaim: submitted(row.LegacyClaim),
			ID: row.ID, ProjectID: row.ProjectID, RequestID: row.RequestID, CreatedAt: row.CreatedAt.Time,
			Reason: row.Reason, State: row.SettlementState, Settlement: decodeReceipt(row.Settlement),
			AmountUSD:          pgNumericToStringPtr(row.SettlementUsd),
			UpstreamStatusCode: pgInt4ToPtr(row.UpstreamStatusCode), FinalStatusCode: pgInt4ToPtr(row.FinalStatusCode),
		}
	}
	c.JSON(http.StatusOK, result)
}
