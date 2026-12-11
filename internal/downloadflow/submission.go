package downloadflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/moviepilot-go/moviepilot-go/internal/database"
	"github.com/moviepilot-go/moviepilot-go/internal/downloader"
	"github.com/moviepilot-go/moviepilot-go/internal/jobs"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/subscription"
)

const submissionRollbackTimeout = 5 * time.Second

var (
	// ErrInvalidSubmissionService 表示下载提交服务缺少必要依赖。
	ErrInvalidSubmissionService = errors.New("下载提交服务依赖不完整")
	// ErrDownloadSubmission 表示下载请求未能安全地原子提交。
	ErrDownloadSubmission = errors.New("提交下载请求失败")
	// ErrDownloadPlanConflict marks a candidate that cannot reuse its immutable plan.
	ErrDownloadPlanConflict = fmt.Errorf("%w：不可变执行计划冲突", ErrDownloadSubmission)
	// ErrDownloadIntentAlreadyCompleted 表示相同候选对应的下载意图已在其他订阅中完成且产物仍存在。
	ErrDownloadIntentAlreadyCompleted = fmt.Errorf("%w：候选下载意图已完成", ErrDownloadSubmission)
	// ErrDownloadIntentArtifactsMissing 表示历史下载意图已完成，但其本地整理产物已全部从磁盘删除，应允许新订阅重新下载。
	ErrDownloadIntentArtifactsMissing = fmt.Errorf("%w：历史下载产物已不存在", ErrDownloadSubmission)
)

// CompletedIntentTargetPathLister 是可选扩展接口：查询已完成下载意图的整理产物路径。
type CompletedIntentTargetPathLister interface {
	ListCompletedIntentTargetPathsTx(ctx context.Context, tx pgx.Tx, intentID uuid.UUID) ([]string, error)
}

// SubmissionTransactionBeginner 是下载提交服务需要的最小事务入口。
type SubmissionTransactionBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SubmissionStore 是下载提交服务需要的最小持久化接口。
type SubmissionStore interface {
	CreateDownloadIntentTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		intent downloader.Intent,
	) (downloader.Intent, error)
	CreateDownloadIntentPlanTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		plan database.DownloadIntentPlan,
	) (database.DownloadIntentPlan, error)
	CreateDownloadIntentSuccessInputTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		input organization.SuccessInput,
	) (organization.SuccessInput, error)
}

// SubscriptionSubmissionStore extends the normal submission transaction with
// the ownership link and subscription state transition required by automatic
// subscription downloads.
type SubscriptionSubmissionStore interface {
	SubmissionStore
	BindDownloadIntentSubscriptionTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		intentID uuid.UUID,
		subscriptionID int64,
	) error
	CompareAndSwapSubscriptionPreciseSearchStateTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		id int64,
		next subscription.State,
	) error
	BindSubscriptionEpisodesTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		subscriptionID int64,
		intentID uuid.UUID,
		episodes []subscription.Episode,
	) error
	VerifySubscriptionEpisodesBoundToIntentTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		subscriptionID int64,
		intentID uuid.UUID,
		episodes []subscription.Episode,
	) error
}

type TargetSubscriptionSubmissionStore interface {
	SubscriptionSubmissionStore
	VerifySubscriptionTargetVersionTx(context.Context, pgx.Tx, string, int64, time.Time) error
}

// TVBestVersionSubmissionStore verifies independent immutable download coverage
// without replacing episode rows that describe an earlier accepted download.
type TVBestVersionSubmissionStore interface {
	VerifyTVBestVersionSubmissionTx(context.Context, pgx.Tx, string, int64, uuid.UUID, []subscription.Episode) (bool, error)
	VerifyTVBestVersionSubmissionReplayTx(context.Context, pgx.Tx, string, int64, uuid.UUID, []subscription.Episode, subscription.State) error
}

// RSSSubscriptionSubmissionStore extends the normal subscription transaction
// with the active-state CAS used by RSS.
type RSSSubscriptionSubmissionStore interface {
	SubscriptionSubmissionStore
	CompareAndSwapSubscriptionRSSStateTx(
		ctx context.Context,
		tx pgx.Tx,
		username string,
		subscriptionID int64,
		expected subscription.State,
	) error
}

// SubmissionEnqueuer 是下载提交服务需要的最小事务入队接口。
type SubmissionEnqueuer interface {
	EnqueueDownloadTx(ctx context.Context, tx pgx.Tx, args jobs.DownloadArgs) error
}

// SubmissionService 将下载意图、不可变计划、成功通知输入和 River 任务原子持久化。
type SubmissionService struct {
	transactions SubmissionTransactionBeginner
	store        SubmissionStore
	enqueuer     SubmissionEnqueuer
}

// NewSubmissionService 创建下载请求原子提交服务。
func NewSubmissionService(
	transactions SubmissionTransactionBeginner,
	store SubmissionStore,
	enqueuer SubmissionEnqueuer,
) (*SubmissionService, error) {
	if transactions == nil || store == nil || enqueuer == nil {
		return nil, ErrInvalidSubmissionService
	}
	return &SubmissionService{
		transactions: transactions,
		store:        store,
		enqueuer:     enqueuer,
	}, nil
}

// Submit 在一个 PostgreSQL 事务内创建下载意图、计划、成功通知输入并入队。
// 返回的 UUID 同时是稳定的下载意图标识和任务业务标识。
func (s *SubmissionService) Submit(
	ctx context.Context,
	username string,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
) (id uuid.UUID, returnErr error) {
	return s.submit(ctx, username, 0, intent, plan, successInput, nil)
}

// SubmitSubscription atomically binds the immutable download facts to one
// pending subscription and schedules its download.
func (s *SubmissionService) SubmitSubscription(
	ctx context.Context,
	username string,
	subscriptionID int64,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
) (id uuid.UUID, returnErr error) {
	if subscriptionID <= 0 || s == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(SubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submit(ctx, username, subscriptionID, intent, plan, successInput, nil)
}

// SubmitSubscriptionEpisodes atomically binds the selected TV episode
// coverage to the immutable download facts and schedules its download.
func (s *SubmissionService) SubmitSubscriptionEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (id uuid.UUID, returnErr error) {
	if subscriptionID <= 0 || s == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(SubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submit(ctx, username, subscriptionID, intent, plan, successInput, episodes)
}

// SubmitSubscriptionTargetEpisodes is the version-checked TV submission path.
func (s *SubmissionService) SubmitSubscriptionTargetEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedUpdatedAt time.Time,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (uuid.UUID, error) {
	if subscriptionID <= 0 || expectedUpdatedAt.IsZero() || s == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(TargetSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, nil, &expectedUpdatedAt, true)
}

// StageSubscriptionEpisodes atomically persists an automatic subscription
// intent without creating a separate River download job. The caller owns its
// immediate execution through Handler.ExecuteIntent.
func (s *SubmissionService) StageSubscriptionEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (id uuid.UUID, returnErr error) {
	if subscriptionID <= 0 || s == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(SubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, nil, nil, false)
}

func (s *SubmissionService) StageSubscriptionTargetEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedUpdatedAt time.Time,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (uuid.UUID, error) {
	if subscriptionID <= 0 || expectedUpdatedAt.IsZero() || s == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(TargetSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, nil, &expectedUpdatedAt, false)
}

// SubmitRSSSubscriptionEpisodes atomically submits an RSS match for a V2 R or
// P subscription. P remains pending-identification so it cannot complete.
func (s *SubmissionService) SubmitRSSSubscriptionEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedState subscription.State,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (id uuid.UUID, returnErr error) {
	if subscriptionID <= 0 || s == nil ||
		(expectedState != subscription.Active && expectedState != subscription.PendingIdentification) {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(RSSSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, &expectedState, nil, true)
}

func (s *SubmissionService) SubmitRSSTargetEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedState subscription.State,
	expectedUpdatedAt time.Time,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (uuid.UUID, error) {
	if subscriptionID <= 0 || expectedUpdatedAt.IsZero() || s == nil ||
		(expectedState != subscription.Active && expectedState != subscription.PendingIdentification) {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(TargetSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	if _, ok := s.store.(RSSSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, &expectedState, &expectedUpdatedAt, true)
}

// StageRSSSubscriptionEpisodes persists one RSS candidate without creating a
// separate River download job. Active and pending-identification CAS semantics
// remain identical to SubmitRSSSubscriptionEpisodes.
func (s *SubmissionService) StageRSSSubscriptionEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedState subscription.State,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (id uuid.UUID, returnErr error) {
	if subscriptionID <= 0 || s == nil ||
		(expectedState != subscription.Active && expectedState != subscription.PendingIdentification) {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(RSSSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, &expectedState, nil, false)
}

func (s *SubmissionService) StageRSSTargetEpisodes(
	ctx context.Context,
	username string,
	subscriptionID int64,
	expectedState subscription.State,
	expectedUpdatedAt time.Time,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (uuid.UUID, error) {
	if subscriptionID <= 0 || expectedUpdatedAt.IsZero() || s == nil ||
		(expectedState != subscription.Active && expectedState != subscription.PendingIdentification) {
		return uuid.Nil, ErrDownloadSubmission
	}
	if _, ok := s.store.(TargetSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	if _, ok := s.store.(RSSSubscriptionSubmissionStore); !ok {
		return uuid.Nil, ErrInvalidSubmissionService
	}
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, &expectedState, &expectedUpdatedAt, false)
}

func (s *SubmissionService) submit(
	ctx context.Context,
	username string,
	subscriptionID int64,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
) (id uuid.UUID, returnErr error) {
	return s.submitWithMode(ctx, username, subscriptionID, intent, plan, successInput, episodes, nil, nil, true)
}

func (s *SubmissionService) submitWithMode(
	ctx context.Context,
	username string,
	subscriptionID int64,
	intent downloader.Intent,
	plan database.DownloadIntentPlan,
	successInput organization.SuccessInput,
	episodes []subscription.Episode,
	rssExpectedState *subscription.State,
	targetExpectedUpdatedAt *time.Time,
	enqueue bool,
) (id uuid.UUID, returnErr error) {
	if ctx == nil || s == nil || s.transactions == nil || s.store == nil || s.enqueuer == nil {
		return uuid.Nil, ErrDownloadSubmission
	}
	if err := ctx.Err(); err != nil {
		return uuid.Nil, err
	}

	tx, err := s.transactions.Begin(ctx)
	if err != nil || tx == nil {
		return uuid.Nil, sanitizedSubmissionError(ctx, err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), submissionRollbackTimeout)
		defer cancel()
		if err := tx.Rollback(rollbackCtx); err != nil && !errors.Is(err, pgx.ErrTxClosed) && returnErr == nil {
			id = uuid.Nil
			returnErr = sanitizedSubmissionError(ctx, err)
		}
	}()

	var storedIntent downloader.Intent
	failStep := func(step string, rawErr error) error {
		if ctx.Err() == nil && rawErr != nil {
			slog.Warn(
				"提交下载意图事务失败",
				"step", step,
				"subscription_id", subscriptionID,
				"intent_id", intent.ID,
				"stored_intent_id", storedIntent.ID,
				"stored_state", storedIntent.State,
				"candidate_key", intent.CandidateKey,
				"cause", rawErr,
			)
		}
		return sanitizedSubmissionError(ctx, rawErr)
	}

	storedIntent, err = s.store.CreateDownloadIntentTx(ctx, tx, username, intent)
	if err != nil || storedIntent.ID == uuid.Nil {
		return uuid.Nil, failStep("create_download_intent", err)
	}
	if subscriptionID > 0 && storedIntent.State == downloader.IntentCompleted {
		if lister, ok := s.store.(CompletedIntentTargetPathLister); ok {
			if targets, listErr := lister.ListCompletedIntentTargetPathsTx(ctx, tx, storedIntent.ID); listErr == nil && completedLocalArtifactsAllMissing(targets) {
				slog.Info(
					"候选资源历史下载产物已从磁盘删除，允许新订阅重新下载",
					"subscription_id", subscriptionID,
					"intent_id", intent.ID,
					"stored_intent_id", storedIntent.ID,
					"candidate_key", intent.CandidateKey,
					"checked_targets", len(targets),
				)
				return uuid.Nil, ErrDownloadIntentArtifactsMissing
			}
		}
		slog.Info(
			"候选资源对应的下载意图已完成，跳过重复提交",
			"subscription_id", subscriptionID,
			"intent_id", intent.ID,
			"stored_intent_id", storedIntent.ID,
			"candidate_key", intent.CandidateKey,
		)
		return uuid.Nil, ErrDownloadIntentAlreadyCompleted
	}

	plan.IntentID = storedIntent.ID
	storedPlan, err := s.store.CreateDownloadIntentPlanTx(ctx, tx, username, plan)
	if ctx.Err() == nil && errors.Is(err, database.ErrDownloadIntentPlanConflict) {
		slog.Warn(
			"候选资源执行计划与既有记录冲突",
			"subscription_id", subscriptionID,
			"intent_id", intent.ID,
			"stored_intent_id", storedIntent.ID,
			"stored_state", storedIntent.State,
			"candidate_key", intent.CandidateKey,
		)
		return uuid.Nil, ErrDownloadPlanConflict
	}
	if err != nil || storedPlan.IntentID != storedIntent.ID {
		return uuid.Nil, failStep("create_download_intent_plan", err)
	}
	successInput.IntentID = storedIntent.ID
	storedSuccessInput, err := s.store.CreateDownloadIntentSuccessInputTx(ctx, tx, username, successInput)
	if ctx.Err() == nil && (errors.Is(err, database.ErrDownloadIntentSuccessInputConflict) || (err == nil && storedSuccessInput.IntentID != storedIntent.ID)) {
		slog.Warn(
			"候选资源成功输入与既有记录冲突",
			"subscription_id", subscriptionID,
			"intent_id", intent.ID,
			"stored_intent_id", storedIntent.ID,
			"stored_success_input_intent_id", storedSuccessInput.IntentID,
			"stored_state", storedIntent.State,
			"candidate_key", intent.CandidateKey,
			"cause", err,
		)
		if storedIntent.State == downloader.IntentCompleted {
			return uuid.Nil, ErrDownloadIntentAlreadyCompleted
		}
		return uuid.Nil, ErrDownloadPlanConflict
	}
	if err != nil {
		return uuid.Nil, failStep("create_download_intent_success_input", err)
	}
	if subscriptionID > 0 {
		subscriptionStore := s.store.(SubscriptionSubmissionStore)
		if targetExpectedUpdatedAt != nil {
			if err := s.store.(TargetSubscriptionSubmissionStore).VerifySubscriptionTargetVersionTx(
				ctx, tx, username, subscriptionID, *targetExpectedUpdatedAt,
			); err != nil {
				return uuid.Nil, failStep("verify_subscription_target_version", err)
			}
		}
		if err := subscriptionStore.BindDownloadIntentSubscriptionTx(
			ctx,
			tx,
			username,
			storedIntent.ID,
			subscriptionID,
		); err != nil {
			if ctx.Err() == nil && errors.Is(err, database.ErrDownloadIntentSubscriptionBindingConflict) &&
				storedIntent.State == downloader.IntentCompleted {
				return uuid.Nil, ErrDownloadIntentAlreadyCompleted
			}
			return uuid.Nil, failStep("bind_download_intent_subscription", err)
		}
		independentTVFacts := false
		var tvBestStore TVBestVersionSubmissionStore
		if storedPlan.TVPriority != nil && storedPlan.TVCoverage != nil {
			var ok bool
			tvBestStore, ok = s.store.(TVBestVersionSubmissionStore)
			if !ok {
				return uuid.Nil, ErrInvalidSubmissionService
			}
			independentTVFacts, err = tvBestStore.VerifyTVBestVersionSubmissionTx(
				ctx, tx, username, subscriptionID, storedIntent.ID, episodes,
			)
			if err != nil {
				return uuid.Nil, failStep("verify_tv_best_version_submission", err)
			}
		}
		replay := false
		var stateErr error
		if rssExpectedState != nil {
			stateErr = s.store.(RSSSubscriptionSubmissionStore).CompareAndSwapSubscriptionRSSStateTx(
				ctx,
				tx,
				username,
				subscriptionID,
				*rssExpectedState,
			)
		} else {
			stateErr = subscriptionStore.CompareAndSwapSubscriptionPreciseSearchStateTx(
				ctx,
				tx,
				username,
				subscriptionID,
				subscription.Acquired,
			)
		}
		if errors.Is(stateErr, database.ErrSubscriptionPreciseSearchStateConflict) && independentTVFacts {
			expectedState := subscription.PendingSearch
			if rssExpectedState != nil {
				expectedState = *rssExpectedState
			}
			if err := tvBestStore.VerifyTVBestVersionSubmissionReplayTx(
				ctx, tx, username, subscriptionID, storedIntent.ID, episodes, expectedState,
			); err != nil {
				return uuid.Nil, failStep("verify_tv_best_version_replay", err)
			}
			replay = true
		} else if errors.Is(stateErr, database.ErrSubscriptionPreciseSearchStateConflict) && len(episodes) > 0 {
			if err := subscriptionStore.VerifySubscriptionEpisodesBoundToIntentTx(
				ctx,
				tx,
				username,
				subscriptionID,
				storedIntent.ID,
				episodes,
			); err != nil {
				return uuid.Nil, failStep("verify_subscription_episodes_bound", err)
			}
			replay = true
		} else if stateErr != nil {
			return uuid.Nil, failStep("compare_and_swap_subscription_state", stateErr)
		}
		if len(episodes) > 0 && !replay && !independentTVFacts {
			if err := subscriptionStore.BindSubscriptionEpisodesTx(
				ctx,
				tx,
				username,
				subscriptionID,
				storedIntent.ID,
				episodes,
			); err != nil {
				return uuid.Nil, failStep("bind_subscription_episodes", err)
			}
		}
	}

	if enqueue {
		if err := s.enqueuer.EnqueueDownloadTx(ctx, tx, jobs.DownloadArgs{
			Username: username,
			IntentID: storedIntent.ID,
		}); err != nil {
			return uuid.Nil, failStep("enqueue_download", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, failStep("commit_tx", err)
	}
	committed = true
	return storedIntent.ID, nil
}

func sanitizedSubmissionError(ctx context.Context, err error) error {
	if ctx != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrDownloadSubmission
}

func completedLocalArtifactsAllMissing(targets []string) bool {
	if len(targets) == 0 {
		return false
	}
	for _, raw := range targets {
		lower := strings.ToLower(strings.TrimSpace(raw))
		for _, remotePrefix := range []string{"u115:", "alipan:", "smb:", "alist:", "rclone:"} {
			if strings.HasPrefix(lower, remotePrefix) {
				return false
			}
		}
	}
	// 优先仅校验正片视频文件：若用户只删除了正片视频、保留了伴生字幕（.srt/.ass）或 .nfo/.jpg，
	// 仍应判定产物已缺失并允许重新下载。
	videoTargets := make([]string, 0, len(targets))
	for _, raw := range targets {
		cleaned := stripLocalStoragePrefix(raw)
		if cleaned != "" && (organization.IsVideoFilename(cleaned) || organization.IsVideoFile(cleaned)) {
			videoTargets = append(videoTargets, raw)
		}
	}
	checkList := targets
	if len(videoTargets) > 0 {
		checkList = videoTargets
	}
	checkedLocal := 0
	for _, raw := range checkList {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		for _, remotePrefix := range []string{"u115:", "alipan:", "smb:", "alist:", "rclone:"} {
			if strings.HasPrefix(lower, remotePrefix) {
				return false
			}
		}
		if strings.HasPrefix(lower, "local:") {
			trimmed = strings.TrimSpace(trimmed[len("local:"):])
		}
		if trimmed == "" {
			continue
		}
		checkedLocal++
		_, err := os.Stat(trimmed)
		if err == nil || !os.IsNotExist(err) {
			return false
		}
	}
	return checkedLocal > 0
}

func stripLocalStoragePrefix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	for _, remotePrefix := range []string{"u115:", "alipan:", "smb:", "alist:", "rclone:"} {
		if strings.HasPrefix(lower, remotePrefix) {
			return ""
		}
	}
	if strings.HasPrefix(lower, "local:") {
		return strings.TrimSpace(trimmed[len("local:"):])
	}
	return trimmed
}
