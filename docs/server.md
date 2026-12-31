# Your own FarGrip server

The server brings your devices together, passes sessions on when two devices cannot connect directly, keeps the accounts, and serves the website with the dashboard. It is one static file, `fargrip-linux`, for any Linux on x86-64. Files for ARM are built too.

You get it by building FarGrip (`dist/fargrip-linux`), or from <https://fargrip.com/dl/fargrip-linux>.

## 1. Open the ports

| Port | What for |
|---|---|
| TCP 443 | the website and the apps, through a web server with HTTPS |
| UDP and TCP 3478 | the relay, for devices that cannot connect directly |
| UDP 50000 to 50999 | the relay's connections (`-relay-ports`) |

## 2. Run it as a service

Put the file in `/opt/fargrip/`, then write `/etc/systemd/system/fargrip.service`:

```ini
[Unit]
Description=FarGrip server
After=network-online.target
Wants=network-online.target

[Service]
WorkingDirectory=/opt/fargrip
EnvironmentFile=-/etc/fargrip.env
ExecStart=/opt/fargrip/fargrip-linux server -listen 127.0.0.1:8780 -trust-proxy -relay :3478 -data /opt/fargrip/fargrip-accounts.json
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload
systemctl enable --now fargrip
```

If the server is behind NAT, as on AWS or Google Cloud, add `-relay-ip` with its public address.

## 3. Put HTTPS in front

The apps only sign in to an account over HTTPS. With nginx:

```nginx
server {
    listen 443 ssl;
    server_name desk.example.com;
    ssl_certificate     /etc/letsencrypt/live/desk.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/desk.example.com/privkey.pem;
    client_max_body_size 10m;

    location / {
        proxy_pass http://127.0.0.1:8780;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        proxy_buffering off;
    }
}
```

`-trust-proxy` makes the server read the visitor's address from `X-Forwarded-For`. Without it everyone looks like one address, and one person guessing passwords uses up the attempts of all others. Use `-trust-proxy=cf` only when your web server can be reached through Cloudflare alone.

## 4. Use it

Open `https://desk.example.com` and create an account. In the Windows app, set the address under Settings › Network. To build an app that uses your server from the start:

```bash
VERSION=1.0.0 BD_DEFAULT_HUB=https://desk.example.com ./build.sh
```

The pages `/privacy` and `/terms` are about the service at fargrip.com. If other people use your server, replace `web/privasi.html` and `web/syarat.html` with your own before you build.

## Sign in with Google (optional)

The server can offer "Continue with Google" next to the email address and password. Google only confirms who someone is: the key that opens the PCs in an account without their PC password still comes from the account password, so people who sign in with Google open each PC with that PC's password, which their device can remember, until they create an account password.

1. In the [Google Cloud console](https://console.cloud.google.com/auth/clients) create an OAuth client of the type "Web application". The scopes `openid` and `email` are enough.
2. Add this authorised redirect URI, with your own address: `https://desk.example.com/api/account/google/callback`
3. Put the client's values in `/etc/fargrip.env`, readable only by root, and start the server with `-site https://desk.example.com`:

```bash
BD_GOOGLE_ID=1234567890-abc.apps.googleusercontent.com
BD_GOOGLE_SECRET=...
```

The log says at the start whether it is on, and which redirect address it uses. Without these values the button isn't shown anywhere.

## Options

`fargrip-linux server -h` lists all of them. The ones you are most likely to need:

| Option | Meaning |
|---|---|
| `-smtp`, or `BD_SMTP` in the environment | sends the code when someone forgets their password: `smtp.example.com:465\|user\|password\|FarGrip <noreply@example.com>`. An address to reply to can follow as a fifth part. Prefer the environment, because options are visible in the list of processes |
| `-admin`, or `BD_ADMIN` | the email address of the account that may open `/admin`, with bug reports and diagnostics. Create that account with "Forgot password?": the code is written to the server's log |
| `-site`, or `BD_SITE` in the environment | the public address of your server, needed for sign-in with Google and for search engines: with it the server has a `robots.txt` and a sitemap, and its pages name that address as the original. A server you built yourself without it asks search engines not to list it. If apps also reach the server under other addresses, such as an old one, add them after a comma |
| `-relay off` | no relay |
| `-relay-mbps 300` | the most traffic through the relay, all sessions together |
| `-dist` | a folder with releases, offered on `/download` and to installed apps |
| `-reports off` | accept no bug reports or diagnostics |

## Updating and backups

Replace the file and restart the service. Update the server before the apps.

Everything the server knows is next to the file given with `-data`: the accounts, `fargrip-hosts.json` with the owner of each PC's ID, and the folder with reports. Keep a copy of them in a safe place. Without them every PC has to sign in again.

## Logs

The log holds PC IDs and when each PC was connected, but no IP addresses and no email addresses. Read it with `journalctl -u fargrip`.
