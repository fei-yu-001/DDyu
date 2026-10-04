"""Write the bcrypt hash in env H into admins.password_hash for DDyu and drop its sessions."""
import datetime
import os
import sqlite3

c = sqlite3.connect("data/backend.db", timeout=10)
now = datetime.datetime.now(datetime.timezone.utc).isoformat(sep=" ")
n = c.execute(
    "update admins set password_hash=?, updated_at=? where username='DDyu'",
    (os.environ["H"], now),
).rowcount
c.execute("delete from admin_sessions where admin_id in (select id from admins where username='DDyu')")
c.commit()
print("updated rows:", n)
