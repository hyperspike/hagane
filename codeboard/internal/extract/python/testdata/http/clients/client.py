import httpx
import requests

BASE_URL = "http://localhost:8000"


def fetch_pet(pet_id):
    return requests.get(f"{BASE_URL}/api/pets/{pet_id}")


def make_pet():
    return httpx.post(BASE_URL + "/api/pets", json={})


def remove_user(uid):
    return requests.request("DELETE", f"/admin/users/{uid}")


def nowhere():
    return requests.get("/does/not/exist")
