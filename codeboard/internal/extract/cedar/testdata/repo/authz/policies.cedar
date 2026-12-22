// Owners may view their documents.
@id("owner-view")
permit (
  principal is App::User,
  action in [App::Action::"view", App::Action::"edit"],
  resource is App::Document
)
when { resource.owner == principal && context.mfa };

@description("Admins may do anything")
permit (principal in App::Group::"admins", action, resource);

forbid (principal == App::User::"mallory", action == App::Action::"edit", resource)
unless { resource has public && principal.manager in App::Group::"leads" };
