package eventbus

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
	"go.opentelemetry.io/otel"
)

const (
	// channel is the notification channel that carries the sequence of every
	// new event.
	channel = "up_events"
	// versionTable records the migrations of the event bus, separately from
	// those of the cache that shares the database.
	versionTable = "eventbus_db_version"
	// migrationLockID is the advisory lock that serializes migrations of the
	// event bus.
	migrationLockID = 0x75706576

	// DefaultLease is how long a replica may handle an exclusive event before
	// another replica takes it over.
	DefaultLease = 5 * time.Minute
	// DefaultMaxAttempts is how often an exclusive event is attempted.
	DefaultMaxAttempts = 5
	// DefaultRetention is how long events are kept.
	DefaultRetention = 7 * 24 * time.Hour
	// DefaultBacklog is how old an exclusive event may be to still be handled
	// if no replica has handled it yet, such as during a rollout.
	DefaultBacklog = time.Hour
	// DefaultSweepInterval is how often unhandled exclusive events are
	// looked for.
	DefaultSweepInterval = 30 * time.Second

	// pruneInterval is how often expired events are deleted.
	pruneInterval = time.Hour
	// queueSize is the number of events a subscription buffers.
	queueSize = 256
	// batchSize is the number of events read at once.
	batchSize = 100
	// seenSize is the number of recent events remembered to deliver events
	// that are both caught up on and notified only once.
	seenSize   = 4096
	minBackoff = time.Second
	// backoffFactor is how much the backoff grows after every failure.
	backoffFactor = 2
	maxBackoff    = 30 * time.Second
)

var (
	// ErrRunning is returned if a subscription is added while the bus runs.
	ErrRunning = errors.New("event bus is already running")
	// ErrInvalidSubscription is returned if a subscription is incomplete.
	ErrInvalidSubscription = errors.New("invalid subscription")
)

// migrations are the goose migrations of the schema.
//
//go:embed migrations/*.sql
var migrations embed.FS

// Options configure the bus.
type Options struct {
	// Replica identifies this replica in claims. Defaults to the hostname,
	// which is the name of the pod.
	Replica string
	// Lease is how long an exclusive event may be handled before another
	// replica takes it over. It also bounds the handling of every event.
	Lease time.Duration
	// MaxAttempts is how often an exclusive event is attempted.
	MaxAttempts int
	// Retention is how long events are kept.
	Retention time.Duration
	// Backlog is how old an unhandled exclusive event may be to be handled.
	Backlog time.Duration
	// SweepInterval is how often unhandled exclusive events are looked for.
	SweepInterval time.Duration
	Logger        *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.Replica == "" {
		hostname, err := os.Hostname()
		if err != nil || hostname == "" {
			hostname = "unknown"
		}

		o.Replica = hostname
	}

	o.Lease = cmp.Or(o.Lease, DefaultLease)
	o.MaxAttempts = cmp.Or(o.MaxAttempts, DefaultMaxAttempts)
	o.Retention = cmp.Or(o.Retention, DefaultRetention)
	o.Backlog = cmp.Or(o.Backlog, DefaultBacklog)
	o.SweepInterval = cmp.Or(o.SweepInterval, DefaultSweepInterval)
	o.Logger = cmp.Or(o.Logger, slog.Default())

	return o
}

// Postgres is an event bus backed by PostgreSQL. Events are stored in a
// table and announced with NOTIFY in the same transaction, so that they are
// announced if and only if they are stored. Every replica LISTENs on a
// dedicated connection and reads the announced events from the table.
//
// Broadcast subscriptions start at the end of the log when the bus starts,
// as replicas build their state on startup anyway, and catch up on events
// published while they were disconnected. Exclusive subscriptions claim
// events in the table and sweep it for events that no replica handled, such
// as events published while all replicas restarted, failed or abandoned.
type Postgres struct {
	pool     *pgxpool.Pool
	opts     Options
	watchers *fanout
	// ready is closed once the bus listens for the first time.
	ready     chan struct{}
	readyOnce sync.Once

	mu      sync.Mutex
	workers []*worker
	running bool

	// The following fields are only accessed by the goroutine of Run.
	cursor    int64
	seen      map[int64]struct{}
	seenOrder []int64
	lastPrune time.Time
}

var _ Publisher = (*Postgres)(nil)

// worker handles the events of a subscription in order.
type worker struct {
	sub   Subscription
	queue chan Envelope
}

// OpenPostgres connects to the database at url and migrates its schema.
func OpenPostgres(ctx context.Context, url string, opts Options) (*Postgres, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("failed to configure database: %w", err)
	}

	// Traces the queries of traced operations, such as requests.
	config.ConnConfig.Tracer = otelpgx.NewTracer()

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("failed to configure database: %w", err)
	}

	bus := &Postgres{
		pool:     pool,
		opts:     opts.withDefaults(),
		watchers: newFanout(),
		ready:    make(chan struct{}),
		seen:     make(map[int64]struct{}, seenSize),
	}

	err = bus.migrate(ctx)
	if err != nil {
		pool.Close()

		return nil, err
	}

	return bus, nil
}

// Close ends all watches and closes all connections. Run must have returned.
func (p *Postgres) Close() {
	p.watchers.close()
	p.pool.Close()
}

// Shutdown ends all watches, so that they do not block a graceful shutdown
// of the server. Clients reconnect to another replica.
func (p *Postgres) Shutdown() {
	p.watchers.close()
}

// Ready is closed once the bus listens for events for the first time, from
// when on broadcast subscriptions receive all published events.
func (p *Postgres) Ready() <-chan struct{} {
	return p.ready
}

// Subscribe registers a subscription. It must be called before Run.
func (p *Postgres) Subscribe(sub Subscription) error {
	if sub.Name == "" || sub.Handler == nil {
		return fmt.Errorf("%w: name and handler are required", ErrInvalidSubscription)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.running {
		return ErrRunning
	}

	for _, subscriber := range p.workers {
		if subscriber.sub.Name == sub.Name {
			return fmt.Errorf("%w: duplicate name %q", ErrInvalidSubscription, sub.Name)
		}
	}

	p.workers = append(p.workers, &worker{sub: sub, queue: make(chan Envelope, queueSize)})

	return nil
}

// Publish implements Publisher. All events are stored in one transaction.
func (p *Postgres) Publish(ctx context.Context, events ...event.Event) error {
	type row struct {
		source, id, typ string
		data            []byte
	}

	rows := make([]row, 0, len(events))

	for _, evt := range events {
		evt = withTrace(ctx, otel.GetTextMapPropagator(), evt)

		err := evt.Validate()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidEvent, err)
		}

		data, err := json.Marshal(evt)
		if err != nil {
			return fmt.Errorf("failed to encode event %s: %w", evt.ID(), err)
		}

		rows = append(rows, row{source: evt.Source(), id: evt.ID(), typ: evt.Type(), data: data})
	}

	err := pgx.BeginFunc(ctx, p.pool, func(transaction pgx.Tx) error {
		for _, stored := range rows {
			_, err := transaction.Exec(ctx, `
				WITH inserted AS (
					INSERT INTO events (source, id, type, event) VALUES ($1, $2, $3, $4)
					ON CONFLICT (source, id) DO NOTHING
					RETURNING sequence
				)
				SELECT pg_notify('`+channel+`', sequence::text) FROM inserted`,
				stored.source, stored.id, stored.typ, stored.data,
			)
			if err != nil {
				return fmt.Errorf("failed to store event %s: %w", stored.id, err)
			}
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to publish events: %w", err)
	}

	return nil
}

// Watch streams all events this replica receives from now on, for example
// to forward them to clients. The channel is closed if the watcher falls
// behind or the bus shuts down; the watcher can then resume with Since. The
// returned function ends the watch.
func (p *Postgres) Watch() (<-chan Envelope, func()) {
	return p.watchers.subscribe()
}

// Since returns up to limit events stored after the given sequence, oldest
// first.
func (p *Postgres) Since(ctx context.Context, sequence int64, limit int) ([]Envelope, error) {
	rows, err := p.pool.Query(ctx,
		"SELECT sequence, event FROM events WHERE sequence > $1 ORDER BY sequence LIMIT $2", sequence, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to read events: %w", err)
	}

	return scanEnvelopes(rows)
}

// Run delivers events to the subscriptions until ctx is cancelled. It
// reconnects with a backoff if the connection to the database fails.
func (p *Postgres) Run(ctx context.Context) error {
	p.mu.Lock()

	if p.running {
		p.mu.Unlock()

		return ErrRunning
	}

	p.running = true
	workers := p.workers
	p.mu.Unlock()

	var wg sync.WaitGroup
	defer wg.Wait()

	for _, subscriber := range workers {
		wg.Go(func() { p.work(ctx, subscriber) })
	}

	started := false
	backoff := minBackoff

	for {
		err := p.listen(ctx, &started, func() { backoff = minBackoff })
		if ctx.Err() != nil {
			return nil
		}

		p.opts.Logger.WarnContext(ctx, "Event bus disconnected",
			slog.Duration("backoff", backoff),
			slog.Any("error", err),
		)

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}

		backoff = min(backoffFactor*backoff, maxBackoff)
	}
}

// listen delivers announced events on a dedicated connection until it fails.
// The first time it starts at the end of the log; afterwards, it catches up
// on the events it missed while it was disconnected.
func (p *Postgres) listen(ctx context.Context, started *bool, connected func()) error {
	conn, err := pgx.ConnectConfig(ctx, p.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("failed to connect: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	_, err = conn.Exec(ctx, "LISTEN "+channel)
	if err != nil {
		return fmt.Errorf("failed to listen: %w", err)
	}

	if *started {
		err = p.catchUp(ctx)
	} else {
		err = p.pool.QueryRow(ctx, "SELECT coalesce(max(sequence), 0) FROM events").Scan(&p.cursor)
	}

	if err != nil {
		return fmt.Errorf("failed to resume: %w", err)
	}

	*started = true

	connected()
	p.readyOnce.Do(func() { close(p.ready) })
	p.sweep(ctx)

	next := time.Now().Add(p.opts.SweepInterval)

	for {
		waitCtx, cancel := context.WithDeadline(ctx, next)
		notification, err := conn.WaitForNotification(waitCtx)

		cancel()

		switch {
		case err == nil:
			p.announced(ctx, notification.Payload)
		case ctx.Err() != nil:
			return ctx.Err() //nolint:wrapcheck // Only used to end the loop.
		case errors.Is(err, context.DeadlineExceeded):
			p.sweep(ctx)
			next = time.Now().Add(p.opts.SweepInterval)
		default:
			return fmt.Errorf("failed to wait for events: %w", err)
		}
	}
}

// announced reads and dispatches the event of a notification.
func (p *Postgres) announced(ctx context.Context, payload string) {
	sequence, err := strconv.ParseInt(payload, 10, 64)
	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Ignoring malformed event notification", slog.String("payload", payload))

		return
	}

	if _, ok := p.seen[sequence]; ok {
		return
	}

	rows, err := p.pool.Query(ctx, "SELECT sequence, event FROM events WHERE sequence = $1", sequence)
	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Failed to read event", slog.Int64("sequence", sequence), slog.Any("error", err))

		return
	}

	envelopes, err := scanEnvelopes(rows)
	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Failed to read event", slog.Int64("sequence", sequence), slog.Any("error", err))

		return
	}

	for _, envelope := range envelopes {
		p.dispatch(ctx, envelope)
	}
}

// catchUp dispatches all events after the cursor.
func (p *Postgres) catchUp(ctx context.Context) error {
	for {
		envelopes, err := p.Since(ctx, p.cursor, batchSize)
		if err != nil {
			return err
		}

		for _, envelope := range envelopes {
			p.dispatch(ctx, envelope)
		}

		if len(envelopes) < batchSize {
			return nil
		}
	}
}

// dispatch hands an event to the watchers and the matching subscriptions.
// Subscriptions that fall behind drop it: exclusive ones pick it up again
// with the next sweep.
func (p *Postgres) dispatch(ctx context.Context, envelope Envelope) {
	if _, ok := p.seen[envelope.Sequence]; ok {
		return
	}

	p.remember(envelope.Sequence)
	p.cursor = max(p.cursor, envelope.Sequence)
	p.watchers.publish(envelope)

	for _, subscriber := range p.workers {
		if !subscriber.sub.matches(envelope.Event.Type()) {
			continue
		}

		select {
		case subscriber.queue <- envelope:
		default:
			p.opts.Logger.WarnContext(ctx, "Dropping event of subscription that fell behind",
				slog.String("subscription", subscriber.sub.Name),
				slog.String("type", envelope.Event.Type()),
				slog.String("id", envelope.Event.ID()),
			)
		}
	}
}

// remember records a dispatched event, forgetting the oldest one once
// seenSize events are remembered.
func (p *Postgres) remember(sequence int64) {
	if len(p.seenOrder) >= seenSize {
		delete(p.seen, p.seenOrder[0])
		p.seenOrder = p.seenOrder[1:]
	}

	p.seen[sequence] = struct{}{}
	p.seenOrder = append(p.seenOrder, sequence)
}

// work handles the events of a subscription until ctx is cancelled.
func (p *Postgres) work(ctx context.Context, subscriber *worker) {
	for {
		select {
		case <-ctx.Done():
			return
		case envelope := <-subscriber.queue:
			eventCtx, span := startHandling(ctx, otel.GetTracerProvider(), otel.GetTextMapPropagator(),
				subscriber.sub, envelope.Event)

			if subscriber.sub.Delivery == Exclusive {
				p.handleExclusive(eventCtx, subscriber.sub, envelope)
			} else {
				err := p.handle(eventCtx, subscriber.sub, envelope)
				if err != nil {
					p.logFailure(eventCtx, subscriber.sub, envelope, 1, err)
				}
			}

			span.End()
		}
	}
}

// handle runs the handler of a subscription, bounded by the lease.
func (p *Postgres) handle(ctx context.Context, sub Subscription, envelope Envelope) error {
	ctx, cancel := context.WithTimeout(ctx, p.opts.Lease)
	defer cancel()

	err := sub.Handler(ctx, envelope.Event)
	if err != nil {
		recordError(ctx, err)
	}

	return err
}

// handleExclusive claims an event for this replica, handles it and records
// the outcome. Failed events are released for a retry after a backoff that
// grows with every attempt, until they ran out of attempts.
func (p *Postgres) handleExclusive(ctx context.Context, sub Subscription, envelope Envelope) {
	var attempts int

	err := p.pool.QueryRow(ctx, `
		INSERT INTO event_claims AS c (subscription, sequence, claimed_by, claimed_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (subscription, sequence) DO UPDATE
		SET claimed_by = EXCLUDED.claimed_by, claimed_at = EXCLUDED.claimed_at, attempts = c.attempts + 1
		WHERE c.completed_at IS NULL
			AND c.claimed_at < now() - make_interval(secs => $4)
			AND c.attempts < $5
		RETURNING c.attempts`,
		sub.Name, envelope.Sequence, p.opts.Replica, p.opts.Lease.Seconds(), p.opts.MaxAttempts,
	).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another replica handles or handled the event.
		return
	}

	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Failed to claim event",
			slog.String("subscription", sub.Name),
			slog.String("id", envelope.Event.ID()),
			slog.Any("error", err),
		)

		return
	}

	handleErr := p.handle(ctx, sub, envelope)

	// Record the outcome even if the bus is shutting down, so that another
	// replica retries the event without waiting for the lease to expire.
	recordCtx := context.WithoutCancel(ctx)

	if handleErr == nil {
		_, err = p.pool.Exec(recordCtx, `
			UPDATE event_claims SET completed_at = now(), error = NULL
			WHERE subscription = $1 AND sequence = $2 AND claimed_by = $3`,
			sub.Name, envelope.Sequence, p.opts.Replica,
		)
	} else {
		p.logFailure(ctx, sub, envelope, attempts, handleErr)

		// Backdate the claim, so that it expires after the backoff instead of
		// the whole lease.
		retryAfter := min(time.Duration(attempts)*p.opts.SweepInterval, p.opts.Lease)
		_, err = p.pool.Exec(recordCtx, `
			UPDATE event_claims SET claimed_at = now() - make_interval(secs => $4), error = $5
			WHERE subscription = $1 AND sequence = $2 AND claimed_by = $3`,
			sub.Name, envelope.Sequence, p.opts.Replica, (p.opts.Lease - retryAfter).Seconds(), handleErr.Error(),
		)
	}

	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Failed to record outcome of event",
			slog.String("subscription", sub.Name),
			slog.String("id", envelope.Event.ID()),
			slog.Any("error", err),
		)
	}
}

func (p *Postgres) logFailure(ctx context.Context, sub Subscription, envelope Envelope, attempt int, err error) {
	p.opts.Logger.WarnContext(ctx, "Failed to handle event",
		slog.String("subscription", sub.Name),
		slog.String("delivery", sub.Delivery.String()),
		slog.String("type", envelope.Event.Type()),
		slog.String("id", envelope.Event.ID()),
		slog.Int("attempt", attempt),
		slog.Any("error", err),
	)
}

// sweep queues the events of exclusive subscriptions that no replica has
// handled within the backlog, or whose claim expired, and prunes expired
// events.
func (p *Postgres) sweep(ctx context.Context) {
	for _, subscriber := range p.workers {
		if subscriber.sub.Delivery != Exclusive {
			continue
		}

		envelopes, err := p.unhandled(ctx, subscriber.sub)
		if err != nil {
			p.opts.Logger.WarnContext(ctx, "Failed to sweep events",
				slog.String("subscription", subscriber.sub.Name),
				slog.Any("error", err),
			)

			continue
		}

		for _, envelope := range envelopes {
			select {
			case subscriber.queue <- envelope:
			default:
			}
		}
	}

	if time.Since(p.lastPrune) < pruneInterval {
		return
	}

	_, err := p.pool.Exec(ctx,
		"DELETE FROM events WHERE published_at < now() - make_interval(secs => $1)", p.opts.Retention.Seconds())
	if err != nil {
		p.opts.Logger.WarnContext(ctx, "Failed to prune events", slog.Any("error", err))

		return
	}

	p.lastPrune = time.Now()
}

// unhandled returns the events of an exclusive subscription that can be
// claimed.
func (p *Postgres) unhandled(ctx context.Context, sub Subscription) ([]Envelope, error) {
	types := sub.Types
	if types == nil {
		types = []string{}
	}

	rows, err := p.pool.Query(ctx, `
		SELECT e.sequence, e.event FROM events e
		LEFT JOIN event_claims c ON c.subscription = $1 AND c.sequence = e.sequence
		WHERE (cardinality($2::text[]) = 0 OR e.type = ANY($2))
			AND e.published_at > now() - make_interval(secs => $3)
			AND (c.sequence IS NULL OR (
				c.completed_at IS NULL
				AND c.claimed_at < now() - make_interval(secs => $4)
				AND c.attempts < $5
			))
		ORDER BY e.sequence
		LIMIT $6`,
		sub.Name, types, p.opts.Backlog.Seconds(), p.opts.Lease.Seconds(), p.opts.MaxAttempts, batchSize,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read unhandled events: %w", err)
	}

	return scanEnvelopes(rows)
}

// migrate applies the migrations of the event bus.
func (p *Postgres) migrate(ctx context.Context) error {
	fsys, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("failed to open migrations: %w", err)
	}

	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrationLockID))
	if err != nil {
		return fmt.Errorf("failed to create migration lock: %w", err)
	}

	store, err := database.NewStore(database.DialectPostgres, versionTable)
	if err != nil {
		return fmt.Errorf("failed to create migration store: %w", err)
	}

	db := stdlib.OpenDBFromPool(p.pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectCustom, db, fsys,
		goose.WithStore(store),
		goose.WithSessionLocker(locker),
	)
	if err != nil {
		return fmt.Errorf("failed to prepare migrations: %w", err)
	}

	_, err = provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("failed to migrate database: %w", err)
	}

	return nil
}

// scanEnvelopes reads rows of sequences and events and closes them.
func scanEnvelopes(rows pgx.Rows) ([]Envelope, error) {
	var envelopes []Envelope

	for rows.Next() {
		var envelope Envelope

		var data []byte

		err := rows.Scan(&envelope.Sequence, &data)
		if err != nil {
			rows.Close()

			return nil, fmt.Errorf("failed to read event: %w", err)
		}

		err = json.Unmarshal(data, &envelope.Event)
		if err != nil {
			rows.Close()

			return nil, fmt.Errorf("failed to decode event %d: %w", envelope.Sequence, err)
		}

		envelopes = append(envelopes, envelope)
	}

	err := rows.Err()
	if err != nil {
		return nil, fmt.Errorf("failed to read events: %w", err)
	}

	return envelopes, nil
}
