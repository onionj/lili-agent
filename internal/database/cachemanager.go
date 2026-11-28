package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

var (
	// ErrNil indicates a cache miss or expired key
	ErrNil = errors.New("cache: key does not exist")

	// Lock errors
	ErrLockNotObtained = errors.New("lock is already held by another process")
	ErrLockFailed      = errors.New("failed to acquire lock")
	ErrLockRelease     = errors.New("failed to release lock")
	ErrLockRefresh     = errors.New("failed to refresh lock")
)

type cacheItem struct {
	value     any
	expiresAt time.Time
}

func (item *cacheItem) isExpired(now time.Time) bool {
	if item.expiresAt.IsZero() {
		return false
	}
	return now.After(item.expiresAt)
}

// Lock represents an acquired in-memory lock
type Lock struct {
	key       string
	owner     string
	expiresAt time.Time
	manager   *CacheManager
}

func (l *Lock) Release(ctx context.Context) error {
	if l == nil || l.manager == nil {
		return nil
	}
	return l.manager.ReleaseLock(ctx, l)
}

func (l *Lock) Refresh(ctx context.Context, ttl time.Duration, options any) error {
	if l == nil || l.manager == nil {
		return ErrLockRefresh
	}
	return l.manager.RefreshLock(ctx, l, ttl)
}

// CacheManager manages in-memory caching and locking with concurrency safety
type CacheManager struct {
	mu        sync.RWMutex
	items     map[string]*cacheItem
	locks     map[string]*Lock
	closeCh   chan struct{}
	closeOnce sync.Once
}

// NewCacheManager initializes a new in-memory CacheManager
func NewCacheManager() *CacheManager {
	cm := &CacheManager{
		items:   make(map[string]*cacheItem),
		locks:   make(map[string]*Lock),
		closeCh: make(chan struct{}),
	}

	go cm.cleanupLoop()

	return cm
}

func (m *CacheManager) cleanupLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.cleanupExpired()
		case <-m.closeCh:
			return
		}
	}
}

func (m *CacheManager) cleanupExpired() {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	for k, v := range m.items {
		if v.isExpired(now) {
			delete(m.items, k)
		}
	}

	for k, l := range m.locks {
		if !l.expiresAt.IsZero() && now.After(l.expiresAt) {
			delete(m.locks, k)
		}
	}
}

// Close gracefully stops the cleanup loop
func (m *CacheManager) Close() error {
	m.closeOnce.Do(func() { close(m.closeCh) })
	return nil
}

// Set stores a key-value pair with an expiration
func (m *CacheManager) Set(ctx context.Context, key string, value any, expiration time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var exp time.Time
	if expiration > 0 {
		exp = time.Now().Add(expiration)
	}

	m.items[key] = &cacheItem{
		value:     value,
		expiresAt: exp,
	}
	return nil
}

// Get retrieves a string value for a key
func (m *CacheManager) Get(ctx context.Context, key string) (string, error) {
	m.mu.RLock()
	item, found := m.items[key]
	m.mu.RUnlock()

	if !found || item.isExpired(time.Now()) {
		if found {
			m.mu.Lock()
			delete(m.items, key)
			m.mu.Unlock()
		}
		return "", ErrNil
	}

	switch v := item.value.(type) {
	case string:
		return v, nil
	case []byte:
		return string(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

// GetDel retrieves and deletes a key atomically
func (m *CacheManager) GetDel(ctx context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	item, found := m.items[key]
	if !found || item.isExpired(time.Now()) {
		if found {
			delete(m.items, key)
		}
		return "", ErrNil
	}

	delete(m.items, key)

	switch v := item.value.(type) {
	case string:
		return v, nil
	case []byte:
		return string(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

// Del deletes one or more keys
func (m *CacheManager) Del(ctx context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, k := range keys {
		delete(m.items, k)
	}
	return nil
}

// Exists checks if a key exists and is not expired
func (m *CacheManager) Exists(ctx context.Context, key string) (bool, error) {
	m.mu.RLock()
	item, found := m.items[key]
	m.mu.RUnlock()

	if !found || item.isExpired(time.Now()) {
		if found {
			m.mu.Lock()
			delete(m.items, key)
			m.mu.Unlock()
		}
		return false, nil
	}
	return true, nil
}

// Incr atomically increments an integer value stored at key with expiration
func (m *CacheManager) Incr(ctx context.Context, key string, expiration time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	item, found := m.items[key]

	if !found || item.isExpired(now) {
		var exp time.Time
		if expiration > 0 {
			exp = now.Add(expiration)
		}
		m.items[key] = &cacheItem{
			value:     int64(1),
			expiresAt: exp,
		}
		return 1, nil
	}

	var current int64
	switch v := item.value.(type) {
	case int64:
		current = v
	case int:
		current = int64(v)
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("value at key %s is not an integer", key)
		}
		current = parsed
	default:
		return 0, fmt.Errorf("value at key %s is not an integer", key)
	}

	current++
	item.value = current
	return current, nil
}

// SetNX sets value if key does not exist or has expired
func (m *CacheManager) SetNX(ctx context.Context, key string, value any, expiration time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	item, found := m.items[key]
	if found && !item.isExpired(now) {
		return false, nil
	}

	var exp time.Time
	if expiration > 0 {
		exp = now.Add(expiration)
	}
	m.items[key] = &cacheItem{
		value:     value,
		expiresAt: exp,
	}
	return true, nil
}

// DecrBy atomically decrements an integer value stored at key
func (m *CacheManager) DecrBy(ctx context.Context, key string, decr int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	item, found := m.items[key]
	if !found || item.isExpired(now) {
		return 0, ErrNil
	}

	var current int64
	switch v := item.value.(type) {
	case int64:
		current = v
	case int:
		current = int64(v)
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("value at key %s is not an integer", key)
		}
		current = parsed
	default:
		return 0, fmt.Errorf("value at key %s is not an integer", key)
	}

	current -= decr
	item.value = current
	return current, nil
}

// AcquireLock acquires an in-memory lock with the given key and TTL
func (m *CacheManager) AcquireLock(ctx context.Context, lockKey string, ttl time.Duration) (*Lock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	existing, found := m.locks[lockKey]
	if found && (existing.expiresAt.IsZero() || existing.expiresAt.After(now)) {
		return nil, ErrLockNotObtained
	}

	var exp time.Time
	if ttl > 0 {
		exp = now.Add(ttl)
	}

	lock := &Lock{
		key:       lockKey,
		owner:     fmt.Sprintf("%d", now.UnixNano()),
		expiresAt: exp,
		manager:   m,
	}

	m.locks[lockKey] = lock
	return lock, nil
}

// ReleaseLock releases an acquired lock
func (m *CacheManager) ReleaseLock(ctx context.Context, lock *Lock) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if lock == nil {
		return nil
	}

	existing, found := m.locks[lock.key]
	if !found {
		return nil
	}

	if existing.owner == lock.owner {
		delete(m.locks, lock.key)
	}
	return nil
}

// RefreshLock refreshes the TTL of an acquired lock
func (m *CacheManager) RefreshLock(ctx context.Context, lock *Lock, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if lock == nil {
		return ErrLockRefresh
	}

	existing, found := m.locks[lock.key]
	if !found || existing.owner != lock.owner {
		return ErrLockRefresh
	}

	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	existing.expiresAt = exp
	lock.expiresAt = exp
	return nil
}

// ─── Session Management ─────────────────────────────────────────────────────

const (
	SessionPrefix  = "session:"
	RefreshLockKey = "lock:refresh:"
)

// SessionData holds user metadata cached alongside both tokens.
type SessionData struct {
	Token        string   `json:"token"`
	RefreshToken string   `json:"refresh_token"`
	Username     string   `json:"username"`
	Roles        []string `json:"roles"`
	Permissions  []string `json:"permissions"`
	IsActive     bool     `json:"is_active"`
}

// SetSession stores the session for a user, replacing any previous one.
func (m *CacheManager) SetSession(ctx context.Context, userID string, session *SessionData, ttl time.Duration) error {
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	return m.Set(ctx, SessionPrefix+userID, string(data), ttl)
}

// GetSession returns the current session for a user, or nil if none.
func (m *CacheManager) GetSession(ctx context.Context, userID string) (*SessionData, error) {
	raw, err := m.Get(ctx, SessionPrefix+userID)
	if errors.Is(err, ErrNil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s SessionData
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// DeleteSession removes the session for a user.
func (m *CacheManager) DeleteSession(ctx context.Context, userID string) error {
	return m.Del(ctx, SessionPrefix+userID)
}
