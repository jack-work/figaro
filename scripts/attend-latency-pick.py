import json, sys

ls = json.load(open(sys.argv[1]))
by = {x["id"]: x for x in ls}


def depth(x):
    n = 0
    while x.get("parent") and x["parent"] in by and n < 500:
        x = by[x["parent"]]
        n += 1
    return n


roles = {"Figaro Engineer", "Figaro Knight", "King of Spain", "Figaro Strategist", "Backend Strategist", "Frontend Strategist", "Inspector"}
holders = [x for x in ls if x.get("mantra") in roles and x["message_count"] >= 100]
holders.sort(key=lambda x: -x["message_count"])
big = sorted(ls, key=lambda x: -x.get("message_count", 0))[:3]
deep = sorted(ls, key=lambda x: (-depth(x), -x["message_count"]))[:3]


def row(x):
    return {"id": x["id"], "handle": x["handle"], "msgs": x["message_count"], "ctx": x.get("context_tokens"), "depth": depth(x), "state": x["state"], "mantra": x.get("mantra", "")[:30]}


print(json.dumps({"holders": [row(x) for x in holders[:3]], "long": [row(x) for x in big], "deep": [row(x) for x in deep]}, indent=1))
