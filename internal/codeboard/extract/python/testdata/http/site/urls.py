from django.urls import include, path

from . import views

urlpatterns = [
    path("blog/", include("blog.urls")),
    path("", views.home),
]
