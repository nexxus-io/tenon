// Package kafka 提供 Tenon 的 Kafka 事件总线 Starter（基于纯 Go 零 CGo 的 franz-go），
// 实现 event.Bus（Publisher + Subscriber）、tenon.Module 与 HealthChecker。
package kafka

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/event"
)

const (
	HeaderEventID      = "x-tenon-event-id"
	HeaderOccurredAt   = "x-tenon-occurred-at"
	MetaPartitionKey   = "partition_key"
	MetaKafkaPartition = "kafka_partition"
	MetaKafkaOffset    = "kafka_offset"
)

// KeyedEvent 为可选扩展接口：自定义事件可实现此接口以显式指定 Kafka Partition Key。
type KeyedEvent interface {
	event.Event
	PartitionKey() string
}

// Config 定义 Kafka Starter 的配置结构。
type Config struct {
	InstanceName       string        `json:"instance_name"`
	Brokers            []string      `json:"brokers"`
	ClientID           string        `json:"client_id"`
	ConsumerGroup      string        `json:"consumer_group"`
	AutoOffsetReset    string        `json:"auto_offset_reset"`
	SASLMechanism      string        `json:"sasl_mechanism"`
	Username           string        `json:"username"`
	Password           string        `json:"password"`
	EnableTLS          bool          `json:"enable_tls"`
	InsecureSkipVerify bool          `json:"insecure_skip_verify"`
	ProduceTimeout     time.Duration `json:"produce_timeout"`
	DialTimeout        time.Duration `json:"dial_timeout"`
}

// DefaultConfig 返回 Kafka Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:    "kafka",
		ClientID:        "tenon-kafka",
		AutoOffsetReset: "latest",
		ProduceTimeout:  10 * time.Second,
		DialTimeout:     5 * time.Second,
	}
}

// Validate 执行 Fail-Fast 校验：Brokers 必填（绝不回退 127.0.0.1），启用 SASL 时用户名密码必填。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("kafka: instance_name cannot be empty")
	}
	if len(c.Brokers) == 0 {
		return errors.New("kafka: brokers is required")
	}
	for _, b := range c.Brokers {
		if strings.TrimSpace(b) == "" {
			return errors.New("kafka: broker item cannot be empty")
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.AutoOffsetReset)) {
	case "", "latest", "earliest":
	default:
		return fmt.Errorf("kafka: invalid auto_offset_reset %q (allowed: latest, earliest)", c.AutoOffsetReset)
	}
	mech := strings.ToUpper(strings.TrimSpace(c.SASLMechanism))
	switch mech {
	case "":
	case "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512":
		if strings.TrimSpace(c.Username) == "" || c.Password == "" {
			return fmt.Errorf("kafka: username and password are required when sasl_mechanism=%s", mech)
		}
	default:
		return fmt.Errorf("kafka: unsupported sasl_mechanism %q", c.SASLMechanism)
	}
	if c.ProduceTimeout <= 0 {
		return errors.New("kafka: produce_timeout must be positive")
	}
	if c.DialTimeout <= 0 {
		return errors.New("kafka: dial_timeout must be positive")
	}
	return nil
}

// BuildKgoOptions 将 Config 映射为 franz-go 客户端选项（含 SASL/TLS/ConsumerGroup）。
func (c Config) BuildKgoOptions(consumeTopics []string) ([]kgo.Opt, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	brokers := make([]string, len(c.Brokers))
	for i, b := range c.Brokers {
		brokers[i] = strings.TrimSpace(b)
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(strings.TrimSpace(c.ClientID)),
		kgo.DialTimeout(c.DialTimeout),
	}
	if c.EnableTLS {
		opts = append(opts, kgo.DialTLSConfig(&tls.Config{
			InsecureSkipVerify: c.InsecureSkipVerify, //nolint:gosec // 仅在用户显式配置时生效
		}))
	}
	if mech, err := buildSASLMechanism(c); err != nil {
		return nil, err
	} else if mech != nil {
		opts = append(opts, kgo.SASL(mech))
	}
	if group := strings.TrimSpace(c.ConsumerGroup); group != "" {
		opts = append(opts, kgo.ConsumerGroup(group))
		if strings.EqualFold(strings.TrimSpace(c.AutoOffsetReset), "earliest") {
			opts = append(opts, kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
		} else {
			opts = append(opts, kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()))
		}
		if len(consumeTopics) > 0 {
			opts = append(opts, kgo.ConsumeTopics(consumeTopics...))
		}
	}
	return opts, nil
}

func buildSASLMechanism(c Config) (sasl.Mechanism, error) {
	switch strings.ToUpper(strings.TrimSpace(c.SASLMechanism)) {
	case "":
		return nil, nil
	case "PLAIN":
		return plain.Auth{User: c.Username, Pass: c.Password}.AsMechanism(), nil
	case "SCRAM-SHA-256":
		return scram.Auth{User: c.Username, Pass: c.Password}.AsSha256Mechanism(), nil
	case "SCRAM-SHA-512":
		return scram.Auth{User: c.Username, Pass: c.Password}.AsSha512Mechanism(), nil
	default:
		return nil, fmt.Errorf("kafka: unsupported sasl_mechanism %q", c.SASLMechanism)
	}
}

// Option 定义 Kafka Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithBrokers(brokers ...string) Option {
	return func(c *Config) { c.Brokers = append([]string(nil), brokers...) }
}

func WithClientID(clientID string) Option {
	return func(c *Config) { c.ClientID = strings.TrimSpace(clientID) }
}

func WithConsumerGroup(group string) Option {
	return func(c *Config) { c.ConsumerGroup = strings.TrimSpace(group) }
}

func WithAutoOffsetReset(mode string) Option {
	return func(c *Config) { c.AutoOffsetReset = strings.TrimSpace(mode) }
}

func WithSASL(mechanism, username, password string) Option {
	return func(c *Config) {
		c.SASLMechanism = strings.TrimSpace(mechanism)
		c.Username = username
		c.Password = password
	}
}

func WithTLS(enable, insecureSkipVerify bool) Option {
	return func(c *Config) {
		c.EnableTLS = enable
		c.InsecureSkipVerify = insecureSkipVerify
	}
}

func WithProduceTimeout(d time.Duration) Option {
	return func(c *Config) { c.ProduceTimeout = d }
}

func WithDialTimeout(d time.Duration) Option {
	return func(c *Config) { c.DialTimeout = d }
}

type kafkaClient interface {
	Ping(ctx context.Context) error
	ProduceSync(ctx context.Context, rec *kgo.Record) error
	PollRecords(ctx context.Context) ([]*kgo.Record, error)
	AddConsumeTopics(topics ...string)
	Close()
}

type realKafkaClient struct {
	raw *kgo.Client
}

func (r realKafkaClient) Ping(ctx context.Context) error { return r.raw.Ping(ctx) }

func (r realKafkaClient) ProduceSync(ctx context.Context, rec *kgo.Record) error {
	return r.raw.ProduceSync(ctx, rec).FirstErr()
}

func (r realKafkaClient) PollRecords(ctx context.Context) ([]*kgo.Record, error) {
	fetches := r.raw.PollFetches(ctx)
	if errs := fetches.Errors(); len(errs) > 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errs[0].Err
	}
	var out []*kgo.Record
	fetches.EachRecord(func(rec *kgo.Record) {
		out = append(out, rec)
	})
	return out, nil
}

func (r realKafkaClient) AddConsumeTopics(topics ...string) {
	r.raw.AddConsumeTopics(topics...)
}

func (r realKafkaClient) Close() { r.raw.Close() }

type clientFactory func(cfg Config, topics []string) (kafkaClient, *kgo.Client, error)

type subEntry struct {
	id      uint64
	handler event.Handler
}

// Starter 是基于 franz-go 的 Kafka 事件总线连接器，实现 event.Bus、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg        Config
	factory    clientFactory
	errHandler func(ctx context.Context, evt event.Event, err error)

	mu            sync.RWMutex
	client        kafkaClient
	raw           *kgo.Client
	started       bool
	closed        bool
	nextSubID     uint64
	subs          map[string][]subEntry
	consumeCancel context.CancelFunc
	wg            sync.WaitGroup
}

// New 通过三层配置覆盖创建 Kafka Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg:     cfg,
		factory: defaultClientFactory,
		subs:    make(map[string][]subEntry),
	}, nil
}

// SetErrorHandler 设置消费端处理事件返回错误时的回调。
func (s *Starter) SetErrorHandler(fn func(ctx context.Context, evt event.Event, err error)) {
	s.mu.Lock()
	s.errHandler = fn
	s.mu.Unlock()
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	cp.Brokers = append([]string(nil), s.cfg.Brokers...)
	return cp
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string { return s.cfg.InstanceName }

// Client 返回底层 *kgo.Client（仅在 Start 成功后非 nil）。
func (s *Starter) Client() *kgo.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.raw
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error { return s.cfg.Validate() }

// Start 初始化 franz-go 客户端、执行连通性 Ping 探测并在配置了 ConsumerGroup 时启动消费循环。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("kafka: starter already started")
	}
	topics := make([]string, 0, len(s.subs))
	for topic := range s.subs {
		topics = append(topics, topic)
	}
	factory := s.factory
	s.mu.Unlock()

	if len(topics) > 0 && strings.TrimSpace(s.cfg.ConsumerGroup) == "" {
		return errors.New("kafka: consumer_group is required when topics are subscribed")
	}

	client, raw, err := factory(s.cfg, topics)
	if err != nil {
		return fmt.Errorf("kafka: create client failed: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, s.cfg.DialTimeout)
	defer cancel()
	if err := client.Ping(pingCtx); err != nil {
		client.Close()
		return fmt.Errorf("kafka: initial ping failed: %w", err)
	}

	s.mu.Lock()
	s.client = client
	s.raw = raw
	s.started = true
	s.closed = false
	if strings.TrimSpace(s.cfg.ConsumerGroup) != "" {
		consumeCtx, cCancel := context.WithCancel(context.Background())
		s.consumeCancel = cCancel
		s.wg.Add(1)
		go s.consumeLoop(consumeCtx, client)
	}
	s.mu.Unlock()
	return nil
}

// Stop 实现 tenon.Module 优雅停机。
func (s *Starter) Stop(ctx context.Context) error {
	return s.Close(ctx)
}

// Close 实现 event.Bus 优雅关闭：停止消费循环、等待在途消息排空并关闭底层连接。
func (s *Starter) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.closed = true
		s.mu.Unlock()
		return nil
	}
	cancel := s.consumeCancel
	client := s.client
	s.consumeCancel = nil
	s.client = nil
	s.raw = nil
	s.started = false
	s.closed = true
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	var waitErr error
	select {
	case <-done:
	case <-ctx.Done():
		waitErr = ctx.Err()
	}

	if client != nil {
		client.Close()
	}
	return waitErr
}

// HealthCheck 实现 tenon.HealthChecker 接口。
func (s *Starter) HealthCheck(ctx context.Context) error {
	s.mu.RLock()
	client := s.client
	started := s.started
	s.mu.RUnlock()
	if !started || client == nil {
		return errors.New("kafka: starter not started")
	}
	if err := client.Ping(ctx); err != nil {
		return fmt.Errorf("kafka: health check failed: %w", err)
	}
	return nil
}

// Publish 实现 event.Publisher SPI：将事件编码为 Kafka Record（含 Partition Key 与 Headers）并同步发送。
func (s *Starter) Publish(ctx context.Context, evt event.Event) error {
	if evt == nil {
		return errors.New("kafka: event cannot be nil")
	}
	topic := strings.TrimSpace(evt.Topic())
	if topic == "" {
		return errors.New("kafka: event topic cannot be empty")
	}

	s.mu.RLock()
	closed := s.closed
	started := s.started
	client := s.client
	s.mu.RUnlock()

	if closed {
		return event.ErrBusClosed
	}
	if !started || client == nil {
		return errors.New("kafka: starter not started")
	}

	rec, err := encodeRecord(topic, evt)
	if err != nil {
		return err
	}

	pubCtx, cancel := context.WithTimeout(ctx, s.cfg.ProduceTimeout)
	defer cancel()
	if err := client.ProduceSync(pubCtx, rec); err != nil {
		return fmt.Errorf("kafka: produce to topic %q failed: %w", topic, err)
	}
	return nil
}

// Subscribe 实现 event.Subscriber SPI：注册主题处理器，若未配置 ConsumerGroup 则立即 Fail-Fast 报错。
func (s *Starter) Subscribe(topic string, handler event.Handler) (func(), error) {
	trimmed := strings.TrimSpace(topic)
	if trimmed == "" {
		return nil, errors.New("kafka: topic cannot be empty")
	}
	if handler == nil {
		return nil, errors.New("kafka: handler cannot be nil")
	}
	if strings.TrimSpace(s.cfg.ConsumerGroup) == "" {
		return nil, errors.New("kafka: consumer_group is required for Subscribe")
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, event.ErrBusClosed
	}
	s.nextSubID++
	id := s.nextSubID
	isNewTopic := len(s.subs[trimmed]) == 0
	s.subs[trimmed] = append(s.subs[trimmed], subEntry{id: id, handler: handler})
	client := s.client
	started := s.started
	s.mu.Unlock()

	if started && client != nil && isNewTopic {
		client.AddConsumeTopics(trimmed)
	}

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			s.mu.Lock()
			list := s.subs[trimmed]
			for i, entry := range list {
				if entry.id == id {
					s.subs[trimmed] = append(list[:i], list[i+1:]...)
					break
				}
			}
			if len(s.subs[trimmed]) == 0 {
				delete(s.subs, trimmed)
			}
			s.mu.Unlock()
		})
	}
	return unsub, nil
}

func (s *Starter) consumeLoop(ctx context.Context, client kafkaClient) {
	defer s.wg.Done()
	for {
		records, err := client.PollRecords(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		for _, rec := range records {
			env := decodeRecord(rec)
			s.dispatch(ctx, env)
		}
	}
}

func (s *Starter) dispatch(ctx context.Context, env event.Envelope) {
	s.mu.RLock()
	entries := append([]subEntry(nil), s.subs[env.EventTopic]...)
	errHook := s.errHandler
	s.mu.RUnlock()

	for _, entry := range entries {
		if err := entry.handler(ctx, env); err != nil && errHook != nil {
			errHook(ctx, env, err)
		}
	}
}

func encodeRecord(topic string, evt event.Event) (*kgo.Record, error) {
	rec := &kgo.Record{Topic: topic}

	var partKey string
	if keyed, ok := evt.(KeyedEvent); ok {
		partKey = strings.TrimSpace(keyed.PartitionKey())
	}

	switch typed := evt.(type) {
	case event.Envelope:
		if partKey == "" {
			if k := strings.TrimSpace(typed.Metadata[MetaPartitionKey]); k != "" {
				partKey = k
			} else if k := strings.TrimSpace(typed.ID); k != "" {
				partKey = k
			}
		}
		if typed.ID != "" {
			rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: HeaderEventID, Value: []byte(typed.ID)})
		}
		if !typed.OccurredAt.IsZero() {
			rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: HeaderOccurredAt, Value: []byte(typed.OccurredAt.UTC().Format(time.RFC3339Nano))})
		}
		for k, v := range typed.Metadata {
			rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
		}
		val, err := marshalPayload(typed.Payload)
		if err != nil {
			return nil, err
		}
		rec.Value = val
	default:
		val, err := marshalPayload(evt)
		if err != nil {
			return nil, err
		}
		rec.Value = val
	}

	if partKey != "" {
		rec.Key = []byte(partKey)
	}
	return rec, nil
}

func decodeRecord(rec *kgo.Record) event.Envelope {
	meta := make(map[string]string, len(rec.Headers)+2)
	meta[MetaKafkaPartition] = strconv.FormatInt(int64(rec.Partition), 10)
	meta[MetaKafkaOffset] = strconv.FormatInt(rec.Offset, 10)
	if len(rec.Key) > 0 {
		meta[MetaPartitionKey] = string(rec.Key)
	}

	var id string
	occurredAt := rec.Timestamp.UTC()
	for _, h := range rec.Headers {
		switch h.Key {
		case HeaderEventID:
			id = string(h.Value)
		case HeaderOccurredAt:
			if t, err := time.Parse(time.RFC3339Nano, string(h.Value)); err == nil {
				occurredAt = t
			}
		default:
			meta[h.Key] = string(h.Value)
		}
	}

	payload := json.RawMessage(append([]byte(nil), rec.Value...))
	return event.Envelope{
		ID:         id,
		EventTopic: rec.Topic,
		OccurredAt: occurredAt,
		Payload:    payload,
		Metadata:   meta,
	}
}

func marshalPayload(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	switch raw := v.(type) {
	case []byte:
		return raw, nil
	case json.RawMessage:
		return raw, nil
	default:
		return json.Marshal(v)
	}
}

func defaultClientFactory(cfg Config, topics []string) (kafkaClient, *kgo.Client, error) {
	opts, err := cfg.BuildKgoOptions(topics)
	if err != nil {
		return nil, nil, err
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, nil, err
	}
	return realKafkaClient{raw: client}, client, nil
}
