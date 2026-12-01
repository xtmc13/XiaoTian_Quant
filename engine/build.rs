//! 构建期从 `proto/matching/v1/matching.proto` 生成 Rust protobuf 消息与
//! tonic gRPC 服务端/客户端桩。
//!
//! 桩输出到 Cargo OUT_DIR，由 `src/main.rs` 以 include! 方式引入。需要本机
//! 已安装 protoc（protoc --version 可识别）；CI/Docker 在构建镜像内提供。
fn main() -> Result<(), Box<dyn std::error::Error>> {
    println!("cargo:rerun-if-changed=../proto/matching/v1/matching.proto");
    println!("cargo:rerun-if-changed=../proto/matching/v1/exit.proto");

    tonic_build::configure()
        .build_server(true)
        .build_client(true)
        .compile_protos(
            &[
                "../proto/matching/v1/matching.proto",
                "../proto/matching/v1/exit.proto",
            ],
            &["../proto"],
        )?;

    Ok(())
}
