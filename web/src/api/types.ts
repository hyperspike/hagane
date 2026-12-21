// Short names for the generated schema types the pages use.
import type { components } from "./schema";

type S = components["schemas"];
export type Repository = S["Repository"];
export type UpdateRepository = S["UpdateRepository"];
export type Collaborator = S["Collaborator"];
export type Role = S["Role"];
export type Transfer = S["Transfer"];
export type Branch = S["Branch"];
export type Tag = S["Tag"];
export type AuthenticatedUser = S["AuthenticatedUser"];
export type UserProfile = S["UserProfile"];
export type IdentityProvider = S["IdentityProvider"];
export type Organization = S["Organization"];
export type CommitPage = S["CommitPage"];
export type Team = S["Team"];
export type GitCommit = S["GitCommit"];
export type TreeEntry = S["TreeEntry"];
export type TreeView = S["TreeView"];
export type BlobView = S["BlobView"];
export type FileContent = S["FileContent"];
export type CommitView = S["CommitView"];
export type CompareView = S["CompareView"];
export type FileStat = S["FileStat"];
export type FileDiff = S["FileDiff"];
export type BlameView = S["BlameView"];
export type Problem = S["Problem"];
export type Visibility = S["Visibility"];
