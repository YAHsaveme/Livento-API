package main

import "time"

type feedbackQuery struct {
	From, To      time.Time
	Bucket        string
	Category      string
	Status        string
	Rating        *int
	FollowUp      *bool
	Limit, Offset int
}

type FeedbackCount struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}

type FeedbackRatingCount struct {
	Rating int   `json:"rating"`
	Count  int64 `json:"count"`
}

type FeedbackTrendBucket struct {
	At    time.Time `json:"at"`
	Count int64     `json:"count"`
}

type FeedbackSummaryResult struct {
	Availability         string                `json:"availability"`
	Reason               string                `json:"reason,omitempty"`
	Window               window                `json:"window"`
	Bucket               string                `json:"bucket"`
	Submissions          *int64                `json:"submissions"`
	UniqueCustomers      *int64                `json:"unique_customers"`
	AverageRating        *float64              `json:"average_rating"`
	RatingDistribution   []FeedbackRatingCount `json:"rating_distribution"`
	CategoryDistribution []FeedbackCount       `json:"category_distribution"`
	SourceDistribution   []FeedbackCount       `json:"source_distribution"`
	FollowUpAllowed      *int64                `json:"follow_up_allowed"`
	NewUnresolved        *int64                `json:"new_unresolved"`
	Trend                []FeedbackTrendBucket `json:"trend"`
}

type FeedbackItem struct {
	ID            string                 `json:"id"`
	SubmittedAt   time.Time              `json:"submitted_at"`
	Category      string                 `json:"category"`
	Rating        *int                   `json:"rating"`
	Message       string                 `json:"message"`
	AllowFollowUp bool                   `json:"allow_follow_up"`
	Status        string                 `json:"status"`
	Source        string                 `json:"source"`
	CustomerID    string                 `json:"customer_id"`
	CustomerName  *string                `json:"customer_name"`
	EmailMasked   *string                `json:"email_masked"`
	PhoneMasked   *string                `json:"phone_masked"`
	WorkspaceID   string                 `json:"workspace_id"`
	WorkspaceName *string                `json:"workspace_name"`
	PlanSummary   []CustomerSubscription `json:"plan_summary"`
}

type FeedbackPageResult struct {
	AppliedStatus string         `json:"applied_status,omitempty"`
	Availability  string         `json:"availability"`
	Reason        string         `json:"reason,omitempty"`
	Items         []FeedbackItem `json:"items"`
	Total         *int64         `json:"total"`
	Limit         int            `json:"limit"`
	Offset        int            `json:"offset"`
	HasMore       bool           `json:"has_more"`
}

type surveyQuery struct {
	From, To      time.Time
	Channel       string
	Cohort        string
	Limit, Offset int
}

type SurveyContact struct {
	UserID               string                 `json:"user_id"`
	Name                 *string                `json:"name"`
	EmailMasked          *string                `json:"email_masked"`
	PhoneMasked          *string                `json:"phone_masked"`
	SignupAt             time.Time              `json:"signup_at"`
	ConsentUpdatedAt     *time.Time             `json:"consent_updated_at"`
	CurrentSubscriptions []CustomerSubscription `json:"current_subscriptions"`
	LastPaidAt           *time.Time             `json:"last_paid_at"`
}

type SurveyContactPage struct {
	Availability        string          `json:"availability"`
	Reason              string          `json:"reason,omitempty"`
	Window              window          `json:"window"`
	Channel             string          `json:"channel"`
	Cohort              string          `json:"cohort"`
	Items               []SurveyContact `json:"items"`
	Limit               int             `json:"limit"`
	Offset              int             `json:"offset"`
	EvaluatedCandidates int             `json:"evaluated_candidates"`
	HasMoreCandidates   bool            `json:"has_more_candidates"`
}
