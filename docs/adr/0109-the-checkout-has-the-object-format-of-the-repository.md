# 0109. The checkout has the object format of the repository

- Status: accepted
- Date: 2026-12-25

## Context

A Git repository names its objects with SHA-1 or with SHA-256, and it has one of the two for good. Git brings no commit from one to the
other: a fetch into a Git directory of the other format fails with `mismatched algorithms`.

The agent made every Git directory with the default of Git, which is SHA-1. A Treebind of a repository that uses SHA-256 failed at its
first fetch with that message, and nothing in the documentation said why. GitHub offers such repositories since December 2026, as a
[public preview](https://blog.github.com/changelog/2026-12-03-sha-256-git-repositories-are-now-in-public-preview/), and Git 3.0 is to make
them by default.

## Decision

The first checkout makes the Git directory in the format of the repository. There is nothing to set.

- The id of the tip that `ls-remote` lists says the format: 40 digits are SHA-1, and 64 are SHA-256.
- A repository with no commit lists no id. Git names the format of such a one only where it refuses a fetch, so the agent makes the Git
  directory with SHA-1 and asks for a commit that no repository has. When Git refuses that for the format, the Git directory, which holds
  nothing yet, is made again with SHA-256. The fetch needs no more than the right to read. It always fails, so its end is not told to the
  check `Reachability`. The first answer of the host has the format. When there is none, because the connection fails or the host refuses
  the credential, the checkout fails as at any other question, with `FetchFailed` or `AuthenticationFailed`, and the next try asks again: a
  format that is guessed would be there for good.
- An agent that is killed while Git makes the Git directory can leave its config, which has the format, with no `HEAD`. Git makes no
  repository over a config of the other format, so the agent removes such a one first.

From then on the format is read from the config of the Git directory, which the agent looks at before every command anyway (ADR 0019).
What depends on it is:

- the empty tree that Git reads its attributes from, so that a `.gitattributes` of the branch does nothing (ADR 0013). A Git that is given
  the id of the other format stops with every command that reads attributes;
- the id of a file that the agent computes itself before a commit and after an update;
- the trees of a Treebind with `spec.repository.path`, whose entries hold ids of 20 or 32 bytes;
- the header that holds the signature of a commit, which is `gpgsig` or `gpgsig-sha256`.

### Why not a setting

The repository has the answer, and a person who has to look it up can only get it wrong.

## Consequences

- A start with a repository that has no commit makes one more call to the Git host.
- Over a connection that does not have version 2 of Git's protocol, as to an ssh server that does not take the variable `GIT_PROTOCOL`,
  an empty repository does not say its format and is taken for SHA-1. The first push to one that uses SHA-256 is then refused, and
  so is every fetch. A first commit that a person makes on the Git host before the Treebind is created avoids that.
- A repository that is made again with the other format under the same URL is not the repository of the checkout any more, as one with
  another history is not: `.treebind/git` has to be emptied for it.
- `make test-sha256` runs the tests of the agent that use a repository with SHA-256, and CI runs it for every change.
