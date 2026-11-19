// Command ciutil 是引擎升级 CI 演练（.github/workflows/engine-upgrade.yml）的签名小工具。
//
// 它只为"以 CI 临时公钥构建的"控制台与 agent 服务：每次运行由 keygen 生成一对新的 ed25519 密钥，
// 公钥通过 -ldflags 注入 license.ciKey 与 pkgsig.ciKey，私钥留在运行器的临时目录。
// 正式与演示构建里这两个变量为空，不信任这里签出的任何东西；仓库里不保存任何密钥。
//
//	ciutil keygen <目录>                       写出 <目录>/priv.b64 与 pub.b64
//	ciutil sign-package <priv> <名称> <版本> <架构> <variant> <包文件> <签名输出>
//	ciutil sign-license <priv> <激活申请.json> <输出>
//	ciutil totp <base32 密钥>                  打印当前 6 位验证码
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/xiaoguan521/cacheos/internal/license"
	"github.com/xiaoguan521/cacheos/internal/pkgsig"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ciutil:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ciutil keygen|sign-package|sign-license|totp ...")
	}
	switch args[0] {
	case "keygen":
		if len(args) != 2 {
			return errors.New("usage: ciutil keygen <dir>")
		}
		return keygen(args[1])
	case "sign-package":
		if len(args) != 8 {
			return errors.New("usage: ciutil sign-package <priv> <name> <version> <arch> <variant> <package> <out>")
		}
		return signPackage(args[1], args[2], args[3], args[4], args[5], args[6], args[7])
	case "sign-license":
		if len(args) != 4 {
			return errors.New("usage: ciutil sign-license <priv> <request.json> <out>")
		}
		return signLicense(args[1], args[2], args[3])
	case "totp":
		if len(args) != 2 {
			return errors.New("usage: ciutil totp <secret>")
		}
		code, err := totp.GenerateCode(strings.TrimSpace(args[1]), time.Now())
		if err != nil {
			return err
		}
		fmt.Println(code)
		return nil
	}
	return fmt.Errorf("unknown subcommand %q", args[0])
}

func keygen(dir string) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "priv.b64"), []byte(base64.StdEncoding.EncodeToString(priv)), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pub.b64"), []byte(base64.StdEncoding.EncodeToString(pub)), 0o644)
}

func readPriv(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, errors.New("bad private key file")
	}
	return ed25519.PrivateKey(raw), nil
}

func signPackage(privPath, name, version, arch, variant, pkgPath, out string) error {
	priv, err := readPriv(privPath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(pkgPath)
	if err != nil {
		return err
	}
	sig, err := pkgsig.Sign(priv, pkgsig.CIKeyID, name, version, arch, variant, data)
	if err != nil {
		return err
	}
	b, err := json.Marshal(sig)
	if err != nil {
		return err
	}
	return os.WriteFile(out, b, 0o644)
}

// signLicense 签发一张演练用 License：企业版、安装 ID 绑定（不绑主机指纹，运行器没有稳定指纹）、30 天有效。
func signLicense(privPath, requestPath, out string) error {
	priv, err := readPriv(privPath)
	if err != nil {
		return err
	}
	rb, err := os.ReadFile(requestPath)
	if err != nil {
		return err
	}
	var req license.ActivationRequest
	if err := json.Unmarshal(rb, &req); err != nil {
		return err
	}
	now := time.Now().UTC()
	p, err := license.BuildPayload(license.IssueOptions{
		KID: license.CIKeyID, CustomerName: "CI engine upgrade drill", Edition: license.EditionEnterprise,
		Hosts: 5, Instances: 50, MemoryGB: 64,
		Days: 30, Maintenance: now.Add(365 * 24 * time.Hour), Binding: "installation_only",
		Request: req, Now: now,
	})
	if err != nil {
		return err
	}
	raw, err := license.Sign(p, priv)
	if err != nil {
		return err
	}
	return os.WriteFile(out, []byte(raw), 0o600)
}
