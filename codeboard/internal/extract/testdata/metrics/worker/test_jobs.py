from prometheus_client import REGISTRY


def test_jobs_counted():
    assert REGISTRY.get_sample_value("shop_jobs_processed_total") == 1
