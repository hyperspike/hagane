from opentelemetry import metrics

meter = metrics.get_meter("worker")

RETRIES = meter.create_counter("shop.job.retries", unit="{retry}")
LAG = meter.create_histogram(
    name="shop.job.lag",
    description="Queue lag",
    unit="ms",
)
