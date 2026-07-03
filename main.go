package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/redis/go-redis/v9"

	"github.com/luuboon/pti-uteq-gateway/internal/config"
	"github.com/luuboon/pti-uteq-gateway/internal/middleware"
	"github.com/luuboon/pti-uteq-gateway/internal/proxy"
	"github.com/luuboon/pti-uteq-gateway/internal/token"
)

func main() {
	// 1. Cargar configuración (falla rápido si falta algo crítico).
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("configuración inválida: %v", err)
	}

	// 2. Conectar a Redis usando la URL de Railway.
	//    redis.ParseURL entiende el formato redis://user:pass@host:port/db
	//    y también rediss:// (con TLS), que es lo que suele dar Railway.
	redisOpt, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		log.Fatalf("REDIS_URL inválida: %v", err)
	}
	rdb := redis.NewClient(redisOpt)

	// Verificamos la conexión a Redis al arrancar.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("no se pudo conectar a Redis: %v", err)
	}
	log.Println("conectado a Redis")

	// 3. Preparar el verificador de JWT (usa el secreto y la denylist de Redis).
	verifier := token.NewVerifier(cfg.JWTSecret, rdb)

	// 4. Crear el reverse proxy hacia el servicio de usuarios.
	userProxy, err := proxy.New(cfg.Services["user"], "/api/users")
	if err != nil {
		log.Fatalf("no se pudo crear el proxy de user: %v", err)
	}

	// 5. Montar el router con Chi.
	r := chi.NewRouter()

	// Middlewares globales: logger, recuperación de panics, CORS y rate limit.
	r.Use(chimw.Logger)
	r.Use(chimw.Recoverer)
	r.Use(middleware.CORS(cfg.AllowOrigin))
	r.Use(middleware.RateLimit(rdb, 100, time.Minute)) // 100 req/min por IP

	// Healthcheck público (Railway lo usa para saber si el servicio está vivo).
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	// Rutas públicas del servicio de usuarios: login y registro NO llevan Auth,
	// porque justamente sirven para obtener el token.
	r.Handle("/api/users/login", userProxy)
	r.Handle("/api/users/register", userProxy)

	// Rutas protegidas: todo lo demás bajo /api/users/* exige JWT válido.
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth(verifier))
		protected.Handle("/api/users/*", userProxy)
	})

	// 6. Arrancar el servidor HTTP.
	addr := ":" + cfg.Port
	log.Printf("Gateway escuchando en %s", addr)
	srv := &http.Server{
		Addr:         addr,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("el servidor se detuvo: %v", err)
	}
}
