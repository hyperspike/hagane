from fastapi import FastAPI

from app.routers import pets

app = FastAPI()
app.include_router(pets.router, prefix="/api")


@app.get("/health")
def health():
    return {"ok": True}
