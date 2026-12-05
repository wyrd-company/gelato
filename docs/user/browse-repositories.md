---
title: Browse repositories in the terminal
product: gelato
order: 2
---

Gelato serves a terminal interface over SSH, where you can read a repository's README, files, commits, branches and tags without cloning it. You need a key with an OpenBao-signed SSH certificate that lets you read the repositories, as in [Push your first repository with a certificate](push-your-first-repository.md).

![Gelato's terminal interface: the repository list, a repository's README, a file and its commit history.](assets/demo.gif)

## Open the interface

Connect to Gelato's SSH port with no command. `<host>` is the Gelato server, and `~/.ssh/gelato` is your key, with its certificate in `~/.ssh/gelato-cert.pub`:

```bash
ssh -i ~/.ssh/gelato -p 23231 <host>
```

The interface opens on **Repositories**, a list of the repositories you may read. Hidden repositories are left out; [`repo hidden`](reference/ssh-command-reference.md#repo-hidden) hides or shows one.

## Move around

| Key | What it does |
| --- | --- |
| `↑` `↓`, or `k` `j` | Move through a list or scroll a page |
| `enter` | Open the repository, file or commit under the cursor |
| `tab`, `shift+tab` | Switch between a repository's **Readme**, **Files**, **Commits**, **Branches** and **Tags** |
| `esc` | Go back |
| `?` | Show or hide every key |
| `q` | Quit |

Open a repository with `enter`: it opens on its README. Press `tab` to reach **Files**, then `enter` on a file to read it, or `tab` again to reach **Commits** and `enter` on a commit to read its diff.

In rendered Markdown, relative link destinations such as `../README.md` appear alongside their labels.

## Read a repository with commands

The same information comes from SSH commands, for scripts and for terminals that cannot show the interface. Each prints its result and exits with status 0; when it fails, it prints `Error:` and the reason, such as `Error: repository not found`, and exits with status 1:

| To | Run |
| --- | --- |
| List the repositories you may read | `ssh -i ~/.ssh/gelato -p 23231 <host> repo list` |
| See a repository's description, branches and default branch | `ssh -i ~/.ssh/gelato -p 23231 <host> repo info <repository>` |
| List the files at the top of the default branch | `ssh -i ~/.ssh/gelato -p 23231 <host> repo tree <repository>` |
| Print a file at a branch, tag or commit | `ssh -i ~/.ssh/gelato -p 23231 <host> repo blob <repository> <ref> <path>` |
| Print a commit and its diff | `ssh -i ~/.ssh/gelato -p 23231 <host> repo commit <repository> <commit>` |
| List the branches or tags | `ssh -i ~/.ssh/gelato -p 23231 <host> repo branch list <repository>`, or `repo tag list` |

`<repository>` is the repository path, such as `platform/api`; `<ref>` is a branch, tag or commit; `<path>` is a file's path in the repository; and `<commit>` is a commit's ID. For example, to print `README.md` on `main` with line numbers:

```bash
ssh -i ~/.ssh/gelato -p 23231 <host> repo blob -l platform/api main README.md
```

The [SSH command reference](reference/ssh-command-reference.md#repo) lists every option.
