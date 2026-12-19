package main

import (
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/anuraghagawane/luma/internal/config"
	"github.com/anuraghagawane/luma/internal/infra/kafka"
	"github.com/anuraghagawane/luma/internal/metrics"
	"github.com/anuraghagawane/luma/internal/repository/elastic"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	cfg, err := config.LoadEnv()
	if err != nil {
		log.Fatalf("Error while parsing env: %v", err)
	}
	elasticAddresses := []string{cfg.ElasticBroker}
	elasticIndex := "logs"
	logRepo, err := elastic.NewLogRepo(elasticAddresses, elasticIndex)
	if err != nil {
		log.Fatalf("Failed to initiate Log repository %v", err)
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := metrics.NewMetrics(reg)

	seeds := []string{cfg.KafkaBroker}
	topicName := "log"
	kafka.CreateTopic(topicName, seeds)
	kafka.CreateTopic("log-dlq", seeds)
	consumer, err := kafka.NewFranzConsumer(seeds, "log-consumer", topicName, logRepo, m)
	if err != nil {
		log.Fatalf("Init error: %v", err)
	}

	defer consumer.Close()

	go func() {
		err := consumer.Start()
		if err != nil {
			log.Printf("error while starting consumer: %v", err)
		}
	}()

	http.HandleFunc("/ping", ping(m))
	http.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	http.ListenAndServe(":8090", nil)

	// Graceful shutdown handling
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan
	log.Println("Shutting down service...")
}

func ping(m *metrics.Metrics) func(w http.ResponseWriter, req *http.Request) {
	return func(w http.ResponseWriter, req *http.Request) {
		timer := prometheus.NewTimer(m.RequestDuration.WithLabelValues("/ping"))
		n := rand.IntN(1000)
		time.Sleep(time.Duration(n) * time.Millisecond)
		m.PingCounter.Inc()

		_, _ = fmt.Fprintf(w, "pong")
		timer.ObserveDuration()
	}
}
