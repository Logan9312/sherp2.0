use super::*;

use futures_util::{SinkExt, StreamExt};
use serde_json::{Value, json};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
};
use tokio_tungstenite::{accept_async, tungstenite::Message as Frame};

struct GatewayProbe(mpsc::Sender<&'static str>);

#[serenity::async_trait]
impl RawEventHandler for GatewayProbe {
    async fn raw_event(&self, _ctx: Context, event: &Event) {
        let name = match event {
            Event::ReactionAdd(_) => "add",
            Event::ReactionRemove(_) => "remove",
            Event::MessageDelete(_) => "delete",
            Event::Unknown(event) => {
                let raw: UnparsedDispatch = serde_json::from_str(event.data.get()).unwrap();
                if raw.t != "MESSAGE_REACTION_REMOVE_EMOJI" {
                    return;
                }
                assert!(matches!(
                    BoardEvent::reaction_from_payload(ReactionAction::ClearEmoji, raw.d).unwrap(),
                    BoardEvent::Reaction(ReactionAction::ClearEmoji, _)
                ));
                "clear"
            }
            _ => return,
        };
        self.0.send(name).await.unwrap();
    }
}

#[tokio::test]
async fn serenity_delivers_clear_emoji_in_gateway_order() -> Result<()> {
    tokio::time::timeout(Duration::from_secs(10), gateway_probe()).await?
}

async fn gateway_probe() -> Result<()> {
    let rest = TcpListener::bind(("127.0.0.1", 0)).await?;
    let socket = TcpListener::bind(("127.0.0.1", 0)).await?;
    let base = format!("http://{}", rest.local_addr()?);
    let gateway = format!("ws://{}", socket.local_addr()?);
    let expected_gateway = gateway.clone();
    let rest_task = tokio::spawn(async move {
        let (mut http, _) = rest.accept().await?;
        let mut request = Vec::new();
        while !request.ends_with(b"\r\n\r\n") {
            request.push(http.read_u8().await?);
        }
        assert!(request.starts_with(b"GET /api/v10/gateway/bot "));
        let body = json!({
            "url": gateway, "shards": 1,
            "session_start_limit": { "total": 100, "remaining": 99, "reset_after": 0, "max_concurrency": 1 }
        }).to_string();
        http.write_all(format!("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}", body.len()).as_bytes()).await
    });
    let socket_task = tokio::spawn(async move {
        let (connection, _) = socket.accept().await?;
        let mut ws = accept_async(connection).await?;
        ws.send(Frame::Text(
            json!({"op":10,"d":{"heartbeat_interval":60000}})
                .to_string()
                .into(),
        ))
        .await?;
        loop {
            let frame = ws.next().await.context("expected identify")??;
            if frame.is_text() && serde_json::from_str::<Value>(frame.to_text()?)?["op"] == 2 {
                break;
            }
        }
        let clear = json!({"channel_id":"43","guild_id":"42","message_id":"44","emoji":{"id":null,"name":"⭐"}});
        let mut reaction = clear.clone();
        reaction["user_id"] = json!("45");
        reaction["burst"] = json!(false);
        reaction["type"] = json!(0);
        let frames = [
            ("MESSAGE_REACTION_ADD", reaction.clone()),
            ("MESSAGE_REACTION_REMOVE_EMOJI", clear),
            ("MESSAGE_REACTION_REMOVE", reaction),
            (
                "MESSAGE_DELETE",
                json!({"id":"44","channel_id":"43","guild_id":"42"}),
            ),
        ];
        for (index, (name, payload)) in frames.into_iter().enumerate() {
            let frame = json!({"op":0,"s":index + 1,"t":name,"d":payload});
            ws.send(Frame::Text(frame.to_string().into())).await?;
        }
        while let Some(frame) = ws.next().await {
            if frame?.is_close() {
                break;
            }
        }
        Ok::<_, anyhow::Error>(())
    });
    let token: Token = "local.test.token".parse()?;
    let http = Arc::new(
        HttpBuilder::new(token.clone())
            .proxy(base)
            .ratelimiter_disabled(true)
            .build(),
    );
    let (sender, mut events) = mpsc::channel(16);
    let mut client =
        ClientBuilder::new_with_http(token, http, GatewayIntents::GUILD_MESSAGE_REACTIONS)
            .raw_event_handler(Arc::new(GatewayProbe(sender)))
            .await?;
    assert_eq!(&*client.ws_url, expected_gateway);
    let shutdown = client.shard_manager.get_shutdown_trigger();
    let client_task = tokio::spawn(async move {
        let result = client.start().await;
        close_gateway(client).await;
        result
    });
    for expected in ["add", "clear", "remove", "delete"] {
        let Some(actual) = events.recv().await else {
            anyhow::bail!("gateway stopped early: {:?}", client_task.await);
        };
        assert_eq!(actual, expected);
    }
    assert!(shutdown());
    client_task.await??;
    rest_task.await??;
    socket_task.await??;
    Ok(())
}
