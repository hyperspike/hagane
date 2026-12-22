import boto3


def handler(event, context):
    """Take an order."""
    boto3.client("sqs")


def raw(event, context):
    pass


def not_configured(event, context):
    pass
