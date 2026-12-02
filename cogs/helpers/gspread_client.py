import asyncio
import json
from google.oauth2 import service_account
import gspread
from helper import get_config

__cfg = get_config().get("faq", {})
GSHEET_URL = __cfg.get("gsheet_url")
GSHEET_TIMEOUT = 15.0

_SCOPES = [
    "https://spreadsheets.google.com/feeds",
    "https://www.googleapis.com/auth/drive",
]


def _open_sheet():
    with open("sherp-service-account-key.json", "r", encoding="utf-8") as f:
        service_account_key = json.load(f)

    credentials = service_account.Credentials.from_service_account_info(
        service_account_key
    )
    creds_with_scope = credentials.with_scopes(_SCOPES)
    client = gspread.authorize(creds_with_scope)
    client.set_timeout(GSHEET_TIMEOUT)

    spreadsheet = client.open_by_url(GSHEET_URL)
    return spreadsheet.sheet1


async def get_sheet():
    return await asyncio.to_thread(_open_sheet)
