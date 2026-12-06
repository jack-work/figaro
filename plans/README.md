# plans

Plans were removed from `main` (e07d07ce, 3a607266) and live in its history:

```sh
git show $(git rev-list -1 HEAD -- plans/<name>.md)^:plans/<name>.md
git log --diff-filter=D --name-only --format= -- plans/ | sort -u
```
