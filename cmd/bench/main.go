package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kanmon-hq/tollgate/internal/config"
	deliveryHttp "github.com/kanmon-hq/tollgate/internal/delivery/http"
	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/cache"
	infraDynamo "github.com/kanmon-hq/tollgate/internal/infrastructure/dynamodb"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/sqlrepo"
	"github.com/kanmon-hq/tollgate/internal/usecase"
	"github.com/redis/go-redis/v9"
)

func main() {
	var (
		totalRequests    int
		concurrency      int
		warmupRequests   int
		targetURL        string
		rawKey           string
		enableCache      bool
		limiterBackend   string
		redisAddr        string
		redisDB          int
		dynamodbEndpoint string
		dynamodbTable    string
	)

	flag.IntVar(&totalRequests, "n", 1000000, "Total number of requests")
	flag.IntVar(&concurrency, "c", 200, "Number of concurrent workers")
	flag.IntVar(&warmupRequests, "warmup", 0, "Number of warmup requests before measurement")
	flag.StringVar(&targetURL, "url", "", "Target URL (e.g. http://localhost:8080/billing/test). If empty, runs in-process benchmark")
	flag.StringVar(&rawKey, "key", "", "API Key for external target URL")
	flag.BoolVar(&enableCache, "cache", false, "In-process mode: enable in-memory key cache (TTL 5m)")
	flag.StringVar(&limiterBackend, "limiter", "memory", "In-process mode: rate limiter backend (memory|redis|valkey|two-tier|dynamodb)")
	flag.StringVar(&redisAddr, "redis", "localhost:6379", "In-process mode: Redis/Valkey address or URL (for redis|valkey|two-tier)")
	flag.IntVar(&redisDB, "redis-db", 0, "In-process mode: Redis/Valkey DB index (ignored when -redis is a URL)")
	flag.StringVar(&dynamodbEndpoint, "dynamodb", "http://localhost:8000", "In-process mode: DynamoDB endpoint URL (for dynamodb limiter)")
	flag.StringVar(&dynamodbTable, "dynamodb-table", "TollgateAPIKeys", "In-process mode: DynamoDB table name (for dynamodb limiter)")
	flag.Parse()

	fmt.Println("==========================================================")
	fmt.Printf("  Tollgate High-Throughput Load Test (%d Requests)\n", totalRequests)
	fmt.Println("==========================================================")

	ctx := context.Background()
	requestURL := targetURL
	authKey := rawKey

	// 外部 URL 未指定時はインプロセス構成を起動
	if requestURL == "" {
		// 1. 下流のモックバックエンドサーバー
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		defer backend.Close()

		// 2. キーリポジトリのセットアップ (SQLite :memory: + 任意でインメモリキャッシュ)
		sqliteRepo, err := sqlrepo.NewSQLiteRepository(ctx, ":memory:")
		if err != nil {
			log.Fatalf("failed to init sqlite repo: %v", err)
		}
		var repo repository.KeyRepository = sqliteRepo
		if enableCache {
			repo = cache.NewCachedKeyRepository(sqliteRepo, 5*time.Minute)
		}

		// 3. レートリミッターのセットアップ
		limiter, cleanupLimiter, err := initBenchLimiter(ctx, limiterBackend, redisAddr, redisDB, dynamodbEndpoint, dynamodbTable)
		if err != nil {
			log.Fatalf("failed to init rate limiter (%s): %v", limiterBackend, err)
		}
		defer cleanupLimiter()

		const benchHashSecret = "bench-api-key-hash-secret"
		keyUsecase := usecase.NewKeyUsecase(repo, benchHashSecret)
		verifyUsecase := usecase.NewVerifyUsecase(repo, limiter, benchHashSecret)

		routes := []*config.RouteConfig{
			{
				Prefix:      "/bench",
				Target:      backend.URL,
				Scope:       "bench:access",
				StripPrefix: true,
			},
		}

		proxyHandler, err := deliveryHttp.NewMultiTargetProxy(routes, "", verifyUsecase)
		if err != nil {
			log.Fatalf("failed to init proxy: %v", err)
		}

		cfg := &config.Config{
			AdminAPIKey: "bench-master-admin-key",
		}
		router := deliveryHttp.NewRouter(cfg, keyUsecase, verifyUsecase, repo, proxyHandler)

		ts := httptest.NewServer(router)
		defer ts.Close()

		// テスト用 API キー発行 (RPM 100,000,000)
		keyOut, err := keyUsecase.CreateKey(ctx, entity.CreateKeyInput{
			Name:         "Bench Key",
			TenantID:     "tenant-bench",
			ServiceID:    "bench-service",
			Scopes:       []string{"bench:access"},
			RateLimitRPM: 100000000,
			MonthlyQuota: 0,
		})
		if err != nil {
			log.Fatalf("failed to create bench key: %v", err)
		}

		requestURL = ts.URL + "/bench/test"
		authKey = keyOut.RawKey
		fmt.Printf("[Mode] In-Process Gateway: %s (cache=%v, limiter=%s)\n", requestURL, enableCache, limiterBackend)
	} else {
		fmt.Printf("[Mode] External Gateway: %s\n", requestURL)
	}

	fmt.Printf("[Config] Total Requests: %d, Concurrency: %d workers, Warmup: %d\n", totalRequests, concurrency, warmupRequests)
	fmt.Println("----------------------------------------------------------")

	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        1000,
			MaxIdleConnsPerHost: 1000,
			IdleConnTimeout:     90 * time.Second,
			DisableKeepAlives:   false,
		},
		Timeout: 5 * time.Second,
	}

	if warmupRequests > 0 {
		runWarmup(ctx, client, requestURL, authKey, warmupRequests, min(concurrency, 50))
	}

	var (
		wg           sync.WaitGroup
		successCount int64
		failCount    int64
		completed    int64
	)

	// サンプリング用（100万件全件保存のメモリ圧迫を防ぐため、10,000件をサンプリング）
	sampleRate := 100
	if totalRequests <= 10000 {
		sampleRate = 1
	}
	sampleCapacity := (totalRequests / sampleRate) + 1
	samples := make([]time.Duration, 0, sampleCapacity)
	var sampleMu sync.Mutex

	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	goroutinesBefore := runtime.NumGoroutine()

	start := time.Now()

	// プログレスバー・定期進捗出力用 Goroutine
	stopProgress := make(chan struct{})
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		var lastCompleted int64
		lastTime := time.Now()

		for {
			select {
			case <-stopProgress:
				return
			case t := <-ticker.C:
				current := atomic.LoadInt64(&completed)
				delta := current - lastCompleted
				durationSec := t.Sub(lastTime).Seconds()
				instantRPS := float64(delta) / durationSec
				pct := float64(current) / float64(totalRequests) * 100
				elapsedSoFar := time.Since(start).Truncate(time.Millisecond)

				fmt.Printf("\r[Progress] %7d / %d (%5.1f%%) | Speed: %7.0f req/s | Elapsed: %v",
					current, totalRequests, pct, instantRPS, elapsedSoFar)

				lastCompleted = current
				lastTime = t
			}
		}
	}()

	// ワーカー処理
	reqChan := make(chan int, concurrency*100)
	go func() {
		for i := 0; i < totalRequests; i++ {
			reqChan <- i
		}
		close(reqChan)
	}()

	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range reqChan {
				reqStart := time.Now()
				req, _ := http.NewRequestWithContext(ctx, "GET", requestURL, nil)
				if authKey != "" {
					req.Header.Set("Authorization", "Bearer "+authKey)
				}

				resp, err := client.Do(req)
				dur := time.Since(reqStart)

				if err == nil && resp.StatusCode == http.StatusOK {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					atomic.AddInt64(&successCount, 1)
				} else {
					if resp != nil {
						_ = resp.Body.Close()
					}
					atomic.AddInt64(&failCount, 1)
				}

				if idx%sampleRate == 0 {
					sampleMu.Lock()
					samples = append(samples, dur)
					sampleMu.Unlock()
				}

				atomic.AddInt64(&completed, 1)
			}
		}()
	}

	wg.Wait()
	close(stopProgress)
	elapsed := time.Since(start)

	fmt.Println() // プログレス改行

	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	goroutinesAfter := runtime.NumGoroutine()

	// サンプリングレイテンシ集計
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	var p50, p90, p99, minLat, maxLat time.Duration
	if len(samples) > 0 {
		minLat = samples[0]
		maxLat = samples[len(samples)-1]
		p50 = samples[int(float64(len(samples))*0.50)]
		p90 = samples[int(float64(len(samples))*0.90)]
		p99 = samples[int(float64(len(samples))*0.99)]
	}

	rps := float64(totalRequests) / elapsed.Seconds()

	fmt.Println("\n==========================================================")
	fmt.Printf("  Tollgate Load Test Summary (%d Requests)\n", totalRequests)
	fmt.Println("==========================================================")
	fmt.Printf("Total Requests:       %d\n", totalRequests)
	fmt.Printf("Concurrency:          %d workers\n", concurrency)
	fmt.Printf("Total Time:           %v\n", elapsed.Truncate(time.Millisecond))
	fmt.Printf("Throughput (RPS):     %.2f req/sec\n", rps)
	fmt.Printf("Success Rate (200):   %d (%.2f%%)\n", successCount, float64(successCount)/float64(totalRequests)*100)
	fmt.Printf("Failure Count:        %d\n", failCount)
	fmt.Println("----------------------------------------------------------")
	fmt.Printf("Latency Min:          %v\n", minLat)
	fmt.Printf("Latency p50:          %v\n", p50)
	fmt.Printf("Latency p90:          %v\n", p90)
	fmt.Printf("Latency p99:          %v\n", p99)
	fmt.Printf("Latency Max:          %v\n", maxLat)
	fmt.Println("----------------------------------------------------------")
	fmt.Printf("Goroutines (Before):  %d -> (After): %d\n", goroutinesBefore, goroutinesAfter)
	fmt.Printf("Memory Alloc (MB):    %.2f MB -> %.2f MB\n", float64(memBefore.Alloc)/(1024*1024), float64(memAfter.Alloc)/(1024*1024))
	fmt.Println("==========================================================")
}

func runWarmup(ctx context.Context, client *http.Client, requestURL, authKey string, count, workers int) {
	if workers <= 0 {
		workers = 1
	}
	ch := make(chan struct{}, count)
	for i := 0; i < count; i++ {
		ch <- struct{}{}
	}
	close(ch)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range ch {
				req, _ := http.NewRequestWithContext(ctx, "GET", requestURL, nil)
				if authKey != "" {
					req.Header.Set("Authorization", "Bearer "+authKey)
				}
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}
		}()
	}
	wg.Wait()
}

func initBenchLimiter(
	ctx context.Context,
	backend, redisAddr string,
	redisDB int,
	dynamodbEndpoint, dynamodbTable string,
) (repository.RateLimiter, func(), error) {
	mode := strings.ToLower(strings.TrimSpace(backend))
	switch mode {
	case "", "memory":
		lim := ratelimit.NewInMemoryRateLimiter(time.Minute)
		return lim, lim.Stop, nil

	case "redis", "valkey":
		rc, err := newBenchRedisClient(ctx, redisAddr, redisDB)
		if err != nil {
			return nil, nil, err
		}
		return ratelimit.NewRedisRateLimiter(rc, time.Minute), func() { _ = rc.Close() }, nil

	case "two-tier", "two_tier", "tiered":
		rc, err := newBenchRedisClient(ctx, redisAddr, redisDB)
		if err != nil {
			return nil, nil, err
		}
		l1 := ratelimit.NewInMemoryRateLimiter(time.Minute)
		l2 := ratelimit.NewRedisRateLimiter(rc, time.Minute)
		lim := ratelimit.NewTwoTierRateLimiter(l1, l2)
		return lim, func() {
			lim.Stop()
			_ = rc.Close()
		}, nil

	case "dynamodb":
		client, err := infraDynamo.NewClient(ctx, infraDynamo.ClientOptions{
			Region:   "ap-northeast-1",
			Endpoint: dynamodbEndpoint,
		})
		if err != nil {
			return nil, nil, err
		}
		return ratelimit.NewDynamoDBRateLimiter(client, dynamodbTable), func() {}, nil

	default:
		return nil, nil, fmt.Errorf("unsupported limiter backend %q (expected: memory, redis, valkey, two-tier, dynamodb)", backend)
	}
}

func newBenchRedisClient(ctx context.Context, addr string, db int) (*redis.Client, error) {
	var opts *redis.Options
	if strings.HasPrefix(addr, "redis://") || strings.HasPrefix(addr, "rediss://") {
		parsed, err := redis.ParseURL(addr)
		if err != nil {
			return nil, fmt.Errorf("parse redis url: %w", err)
		}
		opts = parsed
	} else {
		opts = &redis.Options{
			Addr: addr,
			DB:   db,
		}
	}
	client := redis.NewClient(opts)
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis/valkey (%s): %w", opts.Addr, err)
	}
	return client, nil
}
