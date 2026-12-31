import boto3
from rich.table import Table

dynamodb = boto3.resource("dynamodb")
users_tbl = dynamodb.Table("users")
report = Table("Name")
