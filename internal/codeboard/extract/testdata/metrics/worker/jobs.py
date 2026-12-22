from prometheus_client import Counter, Gauge

JOBS = Counter("jobs_processed", "Jobs processed.", namespace="shop")
INFLIGHT = Gauge(
    "inflight",
    "Jobs in flight.",
    namespace="shop",
    subsystem="worker",
)
