from django.urls import path, re_path

from . import views

urlpatterns = [
    path("<int:pk>/", views.PostDetail.as_view()),
    re_path(r"^archive/(?P<year>[0-9]{4})/$", views.archive),
]
