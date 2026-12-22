from flask import Blueprint, Flask

app = Flask(__name__)
bp = Blueprint("admin", __name__, url_prefix="/ignored")


@bp.route("/users/<int:user_id>", methods=["GET", "DELETE"])
def user(user_id):
    return ""


@app.route("/")
def index():
    return ""


app.register_blueprint(bp, url_prefix="/admin")
