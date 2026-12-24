// Copyright 2019 The go-ethereum Authors
// (original work)
// Copyright 2025 The Viction Authors
// (modifications)
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package posv

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
)

func TestExactValidators(t *testing.T) {
	extraData := "0xd88301010084746f6d6f88676f312e31302e35856c696e7578000000000000001b82c4bf317fcafe3d77e8b444c82715d216afe845b7bd987fa22c9bac89b71f0ded03f6e150ba31ad670b2b166684657ffff95f4810380ae7381e9bb112c8f58ad130d90e0a4d9fb3f5c1b75c401250ce41231d5dd8cdd7499e418b648c00af75d184a2f9aba09a6fa4a46fb1a6a3919b027d9cac5aa689cb8ed0b3a900c0c066293a88332b7c6f0f6f984c5312c5e98ca99ed7fd92be1642fce34eb3e4c4be5fc0a5028763d90a6fa9387c17adde1b80244e7ed8bbf42900"
	extraBuff := hexToBytes(t, extraData)

	validators := make([]common.Address, (len(extraBuff)-ExtraVanity-ExtraSeal)/int(common.AddressLength))
	for i := 0; i < len(validators); i++ {
		copy(validators[i][:], extraBuff[ExtraVanity+i*int(common.AddressLength):])
	}
	count := 0
	for _, validator := range validators {
		count++
		fmt.Println(validator.String())
	}
	fmt.Println("count", count)
}

func TestExtractValidatorsFromCheckpointHeader(t *testing.T) {
	fmt.Println("AT BLOCK 432000")
	extraData := "0xd88301010084746f6d6f88676f312e31302e35856c696e75780000000000000005ca9dc2200a0e2770a1e976e76de5d4c442d27112101a3241e2afaa3db3be54ffa61e598aab85441347c4a5717848ae40c197f75f43857cc478095a169087dada450380fda8a85a59fa62e12f87435b1a582efea50a36677202f8335e3b5f5f105c84851b034ed0d5622deeebcd3f0ed582907eb32989be1b82c4bf317fcafe3d77e8b444c82715d216afe81c452d05a71db6cc45c1d5cf3fab24c511b94eee1c5a1cb41c920c2532cbb77be5845b258eca32f31d50df657b6dce50bac634bf18e2d986d807e940224c061296d2c3263b851482323e304efbf7e6a722d83600ae6876400308489c22a0eeeb0e3eecc92396d4a83ff1d8be8f272b26760f4bba069abe77242bb6cd78888aa6008d5604c27bec558e63e88c243dcc2b82213f0074de98a01503f4d3b43ed9a8254d4462742ce7b6a0b19b8b271d3d8e1c4722e926255076a81dac6a4e4215968eb70bccce0915e232fafcd1a01e6d13e3f598d06d8292343c33a2a13580f70a8e39cda19f489ec445fbecaf8e62aaca395bfded48545c33da992db4810ca4e2db3edaa4397f1c041b8aac7a4c354816de9761cc917e26273aa986da403de34d69dc3b504f6b2dd861706f763cde1a4b9c2c6145b9474b623450a27260392af43d025479726225a4e00e747ad538b21671919d8a3d505d6108a038d6fc857449a2b72cc13ad62e5545b7bd987fa22c9bac89b71f0ded03f6e150ba3147c98fcaf5c1090535af34460ddb8d680939a7d64a05f5aa59e266e5b18cb94a8911897f8ba9c6164a180c8d16e2c98025d1af17baee67976c94c1ab4bce6e15a6b1e96de091c39d8fde4a25b5e5246d4d260349bd3af7a8c7d6666ac124b5d25090c6255074f346288516eca6f82b6503e4e9a5ef90157c511a7abbfce34c2accc457dd76251e3f5f602d4553323c08144fa378b75840928bb3288e9859a88d548979ad989c5aab7210255c3e2dcac24ad3f29c59dc272ee4617fccf73a0752099d95683e64168e5f458ddcd9c3e9a04721ef2ef42e7ea07fc2405b60887a511c04bca0ff8d883e4bd05f26d8e4572163cbb1639f3d8f72b56d26daf711af7f1587845364171929437f8c596f1fd060bb88320642e20ae866072b4c74c87c2fbae39cd74dc4a7db186274de6662bb6114d31420daa282c0b8cbf92f04d196776670fe10f076539459753b7aabc53fc2186440426de605d3582b2723cc66d0da8a4fabf2bba3e29f7a3b86261cd2042a3190c81dd37d0a12e0397daf7a63456481f129ee35ff5ad7fb46f6cb971d73247c2f499e5ed369fddd3f691e32fc5cb4012cb1127c749b9bba3b0602d60a782e78956e7241b9575a7e1e827c7c22834f31075b4530e9e0e2b7815ad87f7d85838d005aa5323845f1aadcf2d6e294eedf809ac597bf056b151a63f3ac4614b15d5ffe41fe80e9b712f9b0b736ddfc5f0b58350aaf03c0c363837c7510997cc48c92b31770fcd4a8f377203722868489fa4a6765f4966812b70d29fc4c05b94c92870923efc3ca3c841dc3d360ac44a4bbc86ae7f287a85d00b8556a28cd9bbbb996cc7673b387c3e58d301eee654d5eb5a1d22528a6f3b5e015c3e7bd9203f6a5a6261f77dac5b238f4cc6f71c0149abf923f4e8dd78ed33d56091fb42e07c3e5b4288d8c92529f1f78293c174b8dcb2f04df8272efb3a72992997090b27a4e74ca13231d37931f488cfdd6d895a512dba9e93814a2cf0925abf2f720c39c2bb798ffa09ae64a3ad63289ee0def385e6455b777e5998bc90b8aa8e3cc51492335f3975d7e7467bd209c09460fcb066fd4b3905a1e28f722b843341f3f9e8503b25ed45d00171b4ca1cf591fd6808fc907a4b619bc5f623d4f5661a5d5e9f23f9ec3011365a5aaba74622cbfb3d4b107802fc5862f0000ab11abee0cb3bdf4aec7a14b0f145581e3b9a000feacad670b2b166684657ffff95f4810380ae7381e9bad80a39b10ddcdee4ff382da2265fd4618ddc4f9af58d18b8344290669aeaac9b6ce98220c0d0947af600c1763c5770f5d979b01548f3cd0dd153593b112c8f58ad130d90e0a4d9fb3f5c1b75c401250b4d4742138288f32c5e24fa211f8ec3511224cecb60ecb217f67856d90d75fa2901b5d4dffe936e5beddc86aba4a26e5cbfb9025160eb1acc76229edc09810b731bddcfd4a70ae9d4c1d386bb18cc75fc275db044645f5b573bf35a5a7c9ad8596547f4fc65b4147012d7d5ca69e4cb74effb16526d4e0f3c6baba341aa8eb40f60718938cd18c0e71365c00c788ceae4edc0f84fa86234df57a76181ae353a9cbff24c7410d3ca7a6d7b24ce2fb8d725fde3badce41231d5dd8cdd7499e418b648c00af75d184a2ceae14d229cd0908a25a9c4fd3e8f1683e2bd7d3d21e5b0a8791da1a221e6cf89e9722e6a5d3a902d55a28c62911542e63d620ded8038ac5a01b9be8d6fa3e7a89bf8c84f0ccd204a15c0d259daf2091d84cb0a032ae5d718cea8039093ba0e5e7051821dabfa0c7198c200e2c732922d20d86f1f9c7935adaefe907dd7fe43b7fbfe9c0e10f0c81c5103d9fde352b140276d0b995c18cc050e763c80b00fcf3dedc08ee911aed142917e19533ff83ebd4d1a144e10ccba001389ee5dd4a856720ee49f7fe29273de504f8888d94a2c48c5e0dc283e0d80001d9eedeec5cace6965cc0cbaa45cf923d8031d494f7fb38ec7a209c7efcfd2e2434f7d4bfcab6bc59756d73effd3d4df11d9595601a6257bd5591046229af7ef32196151b273dd72ea2ab162f7b662837bb60e7f4396421dc83878eabb262806a4e62f5fd5e2721f8bd85a3c371c5b23fddc566ba5dcf33d5619de1f8ced443831be85c1b3bfd7eb3661e601303223cf9aba09a6fa4a46fb1a6a3919b027d9cac5aa689f9d686d311e8534cd1d0e5d0ab3c293f21e95c10fddfc8f6784039d395b71881dba75f2d8b0797f36abc3199d49da3d4a3a498ade4a8d6b515f01ca1a42376a2d3ae91800627763e4c5e1e7a5bdc5e9dc1706c33c9778b04e154b0b3af7431ba9a4f7167d918977f00"
	extraBuff := hexToBytes(t, extraData)

	validators := make([]common.Address, (len(extraBuff)-ExtraVanity-ExtraSeal)/int(common.AddressLength))
	for i := 0; i < len(validators); i++ {
		copy(validators[i][:], extraBuff[ExtraVanity+i*int(common.AddressLength):])
	}
	count := 0
	for _, validator := range validators {
		count++
		fmt.Println(validator.String())
	}
	fmt.Println("count", count)
}

// A checkpoint Extra too short for vanity and seal must give no validator instead
// of a negative slice length.
func TestExtractValidatorsFromShortCheckpointExtra(t *testing.T) {
	for _, n := range []int{0, 1, ExtraVanity, ExtraSeal, 77, ExtraVanity + ExtraSeal - 1} {
		header := &types.Header{Number: big.NewInt(900), Extra: make([]byte, n)}
		var got []common.Address
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("extra of %d bytes: panic %v", n, r)
				}
			}()
			got = ExtractValidatorsFromCheckpointHeader(header)
		}()
		if len(got) != 0 {
			t.Fatalf("extra of %d bytes: validators = %v, want none", n, got)
		}
	}
	// An Extra with vanity, one validator and seal still gives that validator.
	validator := common.HexToAddress("0x1234")
	extra := append(append(make([]byte, ExtraVanity), validator.Bytes()...), make([]byte, ExtraSeal)...)
	if got := ExtractValidatorsFromCheckpointHeader(&types.Header{Extra: extra}); len(got) != 1 || got[0] != validator {
		t.Fatalf("validators = %v, want [%v]", got, validator)
	}
}

func TestExactValidatorsAttestorsFromCheckPointHeader(t *testing.T) {
	extraData := "0xd88301030284746f6d6f88676f312e31302e38856c696e75780000000000000001e798e2b146675436475226b74cbdb6fe76779a01ffbcccdb649ed5c15ad78708d036bcbe599d95032b50915abb2e77ee27b2e46404aa78951e296305ca9dc2200a0e2770a1e976e76de5d4c442d27108e1eb11ba5fc381376e2b06ee0f10dc749ad4ba0c58c84edb09e24b382d64743e6dc57ede9ff52a11670b8e82e8d160649824a492067ff0653dcce61200276667a719285601ec322d5fdc3c58d35c3012101a3241e2afaa3db3be54ffa61e598aab854414199b0367241de0cc1dbb51be6260c1cd751fbf169087dada450380fda8a85a59fa62e12f87435b1a582efea50a36677202f8335e3b5f5f105c84851aeda4a2180a08883e443a7ee5b7670a6a2765251b034ed0d5622deeebcd3f0ed582907eb32989be1b82c4bf317fcafe3d77e8b444c82715d216afe81c452d05a71db6cc45c1d5cf3fab24c511b94eee1c5a1cb41c920c2532cbb77be5845b258eca32f31c9ffde3e0354522c077754c084ea0b583b1844d1d50df657b6dce50bac634bf18e2d986d807e9401d6f64a46dba284d86d7a68fe64a93a48e8b47bc22083a73dc9b09a125ce31644c8328457ff402d9224c061296d2c3263b851482323e304efbf7e6a7243dcc2b82213f0074de98a01503f4d3b43ed9a828931345c04263e15a9c9e1f170c4286ff71046f298b71cabe8ed33e8049257455ccae8545da8a4332fafcd1a01e6d13e3f598d06d8292343c33a2a1395bfded48545c33da992db4810ca4e2db3edaa43aa986da403de34d69dc3b504f6b2dd861706f763cde1a4b9c2c6145b9474b623450a27260392af43d025479726225a4e00e747ad538b21671919d8a3d505d6108a038d6fc857449a2b72cc13ad62e553fbb27b62a088c9a686bafd1a4f55ba34012edb040daf93e4ad57b1735d31f592dc8fdef715bcfc145b7bd987fa22c9bac89b71f0ded03f6e150ba3146020219ce099e90d856589bbc975f7b862a33b647c98fcaf5c1090535af34460ddb8d680939a7d64a05f5aa59e266e5b18cb94a8911897f8ba9c6164a180c8d16e2c98025d1af17baee67976c94c1ab4bce6e15a6b1e96de091c39d8fde4a25b5e5246d4d260349bd3af7a8c7d6666ac124b5d25090c6255074f346288516eca6f82b6503e4e9a5ef90157c50dd4e2dc660ab7b378f5809c837bbd2c7ca291d511a7abbfce34c2accc457dd76251e3f5f602d4553323c08144fa378b75840928bb3288e9859a88d5396fc9d6a2aebd2d93875fa6c0b35ceb1d96fd8548979ad989c5aab7210255c3e2dcac24ad3f29c57d1ea35e5f5142c202e7b61df11d0955da0e18c5aa6d84f51c9df2b0cbbb681feae7eeef6f70ddb5d12aadc8863d52d76b5a7a0c3e0badf352244ad5e5e4647b7499542a2fee51c292a405c9380a6d85ef168cef95a4ff824b6924b888fda43931912cb60887a511c04bca0ff8d883e4bd05f26d8e4572162fb2c979bd88b07cef384153290fc6ed5cee1fb63cbb1639f3d8f72b56d26daf711af7f1587845366072b4c74c87c2fbae39cd74dc4a7db186274de6662bb6114d31420daa282c0b8cbf92f04d196776a80d525467683dfa4a2cd686173b7a23b5db5b86de605d3582b2723cc66d0da8a4fabf2bba3e29f6fbb1b880e4cdbfe449d02e7c3257b180128f7a46ff43adea388adfedcccac887fe4ac8db75861a7719ff6ce58e6ac7654c7925dceb2bf5ac2ef736871ab3b4352084f13bedb15693cd6bb923a1b80a17a3b86261cd2042a3190c81dd37d0a12e0397daf7a63456481f129ee35ff5ad7fb46f6cb971d73247c2f499e5ed369fddd3f691e32fc5cb4012cb1127c749b9bba3b0602d60a782e78956e7241b9575a7d4e3a699f8d79f1428e39659ae03c1410a466e57e1e827c7c22834f31075b4530e9e0e2b7815ad87f7d85838d005aa5323845f1aadcf2d6e294eedf81a2f0340ffbfc672e9b078b787715e50fe75dbf837c7510997cc48c92b31770fcd4a8f37720372284103abef7c2020cfa3d49b2df3f2f38715f537484624a7d4b1fbe699b94fca82652a8fd5b65e81e8597e3920d5bb0e159a2a2d730f21977d89c2270868489fa4a6765f4966812b70d29fc4c05b94c92870923efc3ca3c841dc3d360ac44a4bbc86ae7f2872ad43ec61d562f708248ece68f1494b90bdc2b87a85d00b8556a28cd9bbbb996cc7673b387c3e58b99269ec1e6fd7cd67cf341725e3e4a7dacc1b68d301eee654d5eb5a1d22528a6f3b5e015c3e7bd8dce3cf664542480159bbf31a90979438abde5138ea6f991f61927104031e9283a6373d26aa25e7f9203f6a5a6261f77dac5b238f4cc6f71c0149abf923f4e8dd78ed33d56091fb42e07c3e5b4288d8c9243b7562ec1dc5b89bdeeb0a7b892e425f1561292529f1f78293c174b8dcb2f04df8272efb3a729928f0fb5e0d2e2838c59aa0d7ebae70f3b517b8492997090b27a4e74ca13231d37931f488cfdd6d895a512dba9e93814a2cf0925abf2f720c39c2bb7963695ff2f970c0fc102daf93dc18dd74e8678f198f0997df8c7cb0cf20abe49671c401024be260a98ffa09ae64a3ad63289ee0def385e6455b777e5998bc90b8aa8e3cc51492335f3975d7e7467bd209a3ee73fc8d8227bb5286d5f6cc7aea4246d13e19ba9b426998f34cbffb8e146caaa00d1584120f6a4b619bc5f623d4f5661a5d5e9f23f9ec3011365a6ecad13e4e8eecdfbc0abc517b9ac7322a450d7abee0cb3bdf4aec7a14b0f145581e3b9a000feacac5643a3afa009fd015f55471beca98b2ac7bb62ad23ed4498de754b60feb3c777472eef3b3a1a38ad670b2b166684657ffff95f4810380ae7381e9bad80a39b10ddcdee4ff382da2265fd4618ddc4f9ae8ee6c99b9a3866dff011f46a1a108c7ea77bc2af58d18b8344290669aeaac9b6ce98220c0d0947af600c1763c5770f5d979b01548f3cd0dd153593b09ef8d9b729767289e83a1f9540fd3488da6374b112c8f58ad130d90e0a4d9fb3f5c1b75c401250b1de73603f576af9ed270c42b105a4f915d0a740b4d4742138288f32c5e24fa211f8ec3511224cecb60ecb217f67856d90d75fa2901b5d4dffe936e5c02a3a648f270198a265575888e156030b36b695c1f716d95de19bae6bf244756dce48da9a20271fc51410b4f2157ee8e17af4b68ca97dacc4cd3635c6baba341aa8eb40f60718938cd18c0e71365c00c788ceae4edc0f84fa86234df57a76181ae353a9c99676b7ba2083034e852c90406215271e221c80ce41231d5dd8cdd7499e418b648c00af75d184a2ceae14d229cd0908a25a9c4fd3e8f1683e2bd7d3cecfa097daa184b55806033287f7030bb6cfd9c4cf294612f3ff29ace44fb3a34f8e4b0aeaf5ae48d4a7be440219016ae52bd72c3129ac5f6e95f659d55a28c62911542e63d620ded8038ac5a01b9be8d6fa3e7a89bf8c84f0ccd204a15c0d259daf2091d84c73d638a1f9fc35cbac60f32942a7c8ad1b8dd84cb0a032ae5d718cea8039093ba0e5e7051821d9b42191783c746af8a9c90856c2a4c92b5d03badabfa0c7198c200e2c732922d20d86f1f9c7935adaefe907dd7fe43b7fbfe9c0e10f0c81c5103d9fde298565760f5483a72e49cb83d43150130ebf6bde352b140276d0b995c18cc050e763c80b00fcf3dedab08d451e85bd5e7f134d339059a7aa0e93a6dedc08ee911aed142917e19533ff83ebd4d1a144e07ed86dc2eec16b86b2a59e55105e527fe04822e10ccba001389ee5dd4a856720ee49f7fe29273de1bf7656cbce2c6f33c913c9ed6f3315a2891092e2a8c907a66ec9578af711fe22c55f7cd11b64c5e504f8888d94a2c48c5e0dc283e0d80001d9eedee7f6bfe61d4a9ea143aeeae0ac3dc82c4d575d76ec5cace6965cc0cbaa45cf923d8031d494f7fb38ec7a209c7efcfd2e2434f7d4bfcab6bc59756d73efc93aab7a27eea445a23e8265566e29af043cf1f08ab2ef31c64980d6d2fd9094a25420fc677babf4396421dc83878eabb262806a4e62f5fd5e2721f5c893a928a2feac9de63456517f92680da99076f8bd85a3c371c5b23fddc566ba5dcf33d5619de1f904a2551b188e1ea8bce26d943af1069c1b18a2f9aba09a6fa4a46fb1a6a3919b027d9cac5aa689f9d686d311e8534cd1d0e5d0ab3c293f21e95c10fa6db7fe0d4e3882adc211dd4a4dd0f5c0d69e9bfddfc8f6784039d395b71881dba75f2d8b0797f37deae650d23614aa9551ec2e3f740fbb25b0cf39b3947a12357b64507f4a4147338e4e27bde863f16e4a2ee034c418ed0220463f3761833cf77a82ead8ce5e3801"
	extraBuff := hexToBytes(t, extraData)
	newAttestorsData := "0x003130370000383900003336003133380031333600313432000034380000373600003831000000330000333100003931000032340000383500003833000035320000373200003939000039340000313600003435003131390031333700313232000033340031323800313434000037330000323200003139003132350000323100313237003134380000333200000039000039330000003600000038000038370000373700003635000031350000363900003430003133310000393600003739000034320000353400003830000036300000393500003735003131350000313300313335000031380031333400003537000031310000383600003230003131360000373000313430003131380000393200003330003131340000363100313439000033390031323600000032000036360031303900000037000035350031343700003238003130320000353300003338000039370031323000003237000038340000343900000030000031320000313400003832000038380031343300003235000034330000003500313036000037380000333700003538003131310031333900313132000037310000353600003239000034360000393000003637000036340000313000313137003132340031333300313030000035300031303400003531000034340031323300313231003130330031343600313038003132390031333200003632000031370000333300313130000032330000333500003539003134350031303500313431000032360000003400003638003133300000373400003431000036330031313300000031003130310000343700003938"
	newAttestorsBuff := hexToBytes(t, newAttestorsData)

	newValidators := make([]common.Address, (len(extraBuff)-ExtraVanity-ExtraSeal)/int(common.AddressLength))
	for i := 0; i < len(newValidators); i++ {
		copy(newValidators[i][:], extraBuff[ExtraVanity+i*int(common.AddressLength):])
	}

	newAttestorIdxs := DecodeAttestorsFromHeader(newAttestorsBuff)
	if len(newAttestorIdxs) != len(newValidators) {
		t.Fatalf("attestor index count %d != m1 count %d", len(newAttestorIdxs), len(newValidators))
	}
	n := uint64(len(newValidators))
	newAttestors := make([]common.Address, len(newValidators))
	for i, idx := range newAttestorIdxs {
		attIdx := uint64(idx) % n
		newAttestors[i] = newValidators[attIdx]
	}
	// Offset from TIP randomize (see internal/victionapi/validator.go getCreatorAttestorPairs) is 0 here — pass block number + config if needed.
	for i := range newValidators {
		fmt.Printf("newValidators[%d]=%s newAttestors[%d]=%s attestorIdx=%d\n", i, newValidators[i].Hex(), i, newAttestors[i].Hex(), newAttestorIdxs[i])
	}
	fmt.Println("len(newValidators)", len(newValidators), "len(newAttestors)", len(newAttestors))
}

func TestRecoverSignerFromExtraData(t *testing.T) {
	extraData := "0xda83010919846765746889676f312e31392e31338664617277696e0000000000d13e055509efbed271d2df23ba980baa411b04779f23c94d7dcfea008886ce1559eb224e2caef688c3add27be4be580ead9a5aa54752c3bcf7c8afaca498321300"
	extraBuff := hexToBytes(t, extraData)

	if len(extraBuff) < ExtraVanity+ExtraSeal {
		t.Fatalf("extra too short: got %d need >= %d", len(extraBuff), ExtraVanity+ExtraSeal)
	}

	header := makePosvTestHeader(t, extraBuff)

	signature := header.Extra[len(header.Extra)-ExtraSeal:]
	pubkey, err := crypto.Ecrecover(SealHash(header).Bytes(), signature)
	var signer common.Address
	if err == nil {
		copy(signer[:], crypto.Keccak256(pubkey[1:])[12:])
	}

	fmt.Println("[POSV-miner]", signer.Hex())

	if err != nil {
		t.Fatalf("RecoverSignerFromHeader: %v", err)
	}
	if signer == (common.Address{}) {
		t.Fatal("recovered signer is zero")
	}
	if signer == header.Coinbase {
		t.Fatal("expected sealer from extraData seal, not etherbase")
	}
}

// Check that a checkpoint created by Prepare carries the set elected at the gap
// block (SignersNext), the set verifyValidators checks it against.
func TestPrepareCheckpointWritesNextEpochSigners(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	addrs := make([]common.Address, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	a, b, c, d := addrs[0], addrs[1], addrs[2], addrs[3]
	current := []common.Address{a, b, c} // set of the epoch that is ending (genesis)

	tests := []struct {
		name      string
		next      []common.Address // set elected at the gap block
		penalties []common.Address
		want      []common.Address // validators the checkpoint must carry
	}{
		{"candidate set changed", []common.Address{a, b, d}, nil, []common.Address{a, b, d}},
		{"candidate set unchanged", []common.Address{a, b, c}, nil, []common.Address{a, b, c}},
		{"candidate set changed, b penalized", []common.Address{a, b, d}, []common.Address{b}, []common.Address{a, d}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := makeCheckpointTestChain(t, keys[:3])
			checkpoint := chain.config.Posv.Epoch
			gapBlock := checkpoint - chain.config.Posv.Gap
			backend := checkpointTestBackend{validators: tt.next, penalties: tt.penalties}
			// Each node stores the gap block's elected set itself, as UpdateValidators does.
			newNode := func() *Posv {
				e := New(chain.config.Posv, rawdb.NewMemoryDatabase())
				e.SetBackend(backend)
				if err := e.SetCheckpointSigners(chain, chain.GetHeaderByNumber(gapBlock), tt.next); err != nil {
					t.Fatal(err)
				}
				return e
			}
			producer, verifier := newNode(), newNode()
			producer.Authorize(a, nil) // a is in the ending epoch's set, so it may create the checkpoint

			header := &types.Header{ParentHash: chain.CurrentHeader().Hash(), Number: new(big.Int).SetUint64(checkpoint), GasLimit: params.GenesisGasLimit}
			if err := producer.Prepare(chain, header); err != nil {
				t.Fatal(err)
			}
			if got := ExtractValidatorsFromCheckpointHeader(header); !common.AreSimilarSlices(got, tt.want) {
				t.Fatalf("checkpoint validators = %v, want %v", got, tt.want)
			}
			if err := verifier.verifyValidators(chain, header, nil, nil); err != nil {
				t.Fatalf("checkpoint rejected: %v", err)
			}

			// The verifier must reject a checkpoint that carries the ending epoch's set.
			stale := common.SetSubstract(current, tt.penalties)
			if common.AreSimilarSlices(stale, tt.want) {
				return
			}
			bad := types.CopyHeader(header)
			bad.Extra = append([]byte{}, header.Extra[:ExtraVanity]...)
			for _, v := range stale {
				bad.Extra = append(bad.Extra, v.Bytes()...)
			}
			bad.Extra = append(bad.Extra, make([]byte, ExtraSeal)...)
			if err := verifier.verifyValidators(chain, bad, nil, nil); !errors.Is(err, errInvalidCheckpointValidators) {
				t.Fatalf("checkpoint with the ending epoch's set: err = %v, want %v", err, errInvalidCheckpointValidators)
			}
		})
	}
}

// Check that Prepare clears the coinbase and nonce set by the caller, and does not
// keep the signer lock when the parent header is missing.
func TestPrepareClearsVoteFieldsAndReleasesLock(t *testing.T) {
	key, _ := crypto.GenerateKey()
	signer := crypto.PubkeyToAddress(key.PublicKey)
	chain := makeCheckpointTestChain(t, []*ecdsa.PrivateKey{key})
	parent := chain.GetHeaderByNumber(5)
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())

	header := &types.Header{ParentHash: parent.Hash(), Number: big.NewInt(6), Coinbase: signer, Nonce: types.EncodeNonce(1)}
	if err := engine.Prepare(chain, header); err != nil {
		t.Fatal(err)
	}
	if header.Coinbase != (common.Address{}) || header.Nonce != (types.BlockNonce{}) {
		t.Errorf("coinbase = %v, nonce = %v, want both zero", header.Coinbase, header.Nonce)
	}

	// The snapshot is cached but its header is gone, as after a rewind.
	missing := common.HexToHash("0x01")
	engine.recents.Add(missing, newSnapshot(chain.config.Posv, engine.signatures, 5, missing, []common.Address{signer}))
	err := engine.Prepare(chain, &types.Header{ParentHash: missing, Number: big.NewInt(6)})
	if !errors.Is(err, consensus.ErrUnknownAncestor) {
		t.Fatalf("Prepare with missing parent = %v, want %v", err, consensus.ErrUnknownAncestor)
	}
	if !engine.lock.TryLock() {
		t.Fatal("Prepare kept the signer lock")
	}
	engine.lock.Unlock()
}

// Check that VerifyCreator accepts a block sealed by a validator of its epoch and
// rejects one sealed by anyone else or carrying no valid seal.
func TestVerifyCreator(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 3)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	outsider, _ := crypto.GenerateKey()
	chain := makeCheckpointTestChain(t, keys)
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	head := chain.CurrentHeader()

	sealedBy := func(key *ecdsa.PrivateKey) *types.Header {
		h := types.CopyHeader(head)
		sig, err := crypto.Sign(SealHash(h).Bytes(), key)
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
		return h
	}
	junk := types.CopyHeader(head)
	copy(junk.Extra[len(junk.Extra)-ExtraSeal:], bytes.Repeat([]byte{0x01}, ExtraSeal))
	short := types.CopyHeader(head)
	short.Extra = short.Extra[:ExtraVanity]

	for _, tt := range []struct {
		name   string
		header *types.Header
		ok     bool
	}{
		{"sealed by a validator", head, true},
		{"sealed by another validator", sealedBy(keys[0]), true},
		{"sealed by an outsider", sealedBy(outsider), false},
		{"junk seal", junk, false},
		{"no seal", short, false},
	} {
		err := engine.VerifyCreator(chain, tt.header)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want ok %v", tt.name, err, tt.ok)
		}
	}
}

// Check that a block may only be created by a validator of the checkpoint lists, which
// are after penalties: a validator penalized at the checkpoint is still in the snapshot's
// signers (the elected set), but may not create blocks. A checkpoint may be created by a
// validator of the ending epoch or of the one it starts.
func TestVerifyCreatorRejectsPenalizedValidator(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 5)
	addrs := make([]common.Address, 5)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	a, b, c, d, e := 0, 1, 2, 3, 4
	chain := makeCheckpointTestChain(t, keys[:3]) // genesis lists A B C
	checkpoint := chain.config.Posv.Epoch
	elected := []common.Address{addrs[a], addrs[b], addrs[d], addrs[e]}
	backend := checkpointTestBackend{validators: elected, penalties: []common.Address{addrs[d]}}
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	engine.SetBackend(backend)
	if err := engine.SetCheckpointSigners(chain, chain.GetHeaderByNumber(checkpoint-chain.config.Posv.Gap), elected); err != nil {
		t.Fatal(err)
	}
	sealedBy := func(h *types.Header, key int) *types.Header {
		h = types.CopyHeader(h)
		sig, err := crypto.Sign(SealHash(h).Bytes(), keys[key])
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
		return h
	}

	// Checkpoint 10 lists the elected set without D: A B E.
	engine.Authorize(addrs[a], nil)
	cp := &types.Header{ParentHash: chain.CurrentHeader().Hash(), Number: new(big.Int).SetUint64(checkpoint),
		GasLimit: params.GenesisGasLimit, UncleHash: types.CalcUncleHash(nil), Posv: true}
	if err := engine.Prepare(chain, cp); err != nil {
		t.Fatal(err)
	}
	list := ExtractValidatorsFromCheckpointHeader(cp)
	if !common.AreSimilarSlices(list, []common.Address{addrs[a], addrs[b], addrs[e]}) {
		t.Fatalf("checkpoint validators = %v, want A B E", list)
	}
	for _, tt := range []struct {
		name    string
		creator int
		ok      bool
	}{
		{"checkpoint by A, in both lists", a, true},
		{"checkpoint by C, validator of the ending epoch only", c, true},
		{"checkpoint by E, validator of the new epoch only", e, true},
		{"checkpoint by D, penalized and in neither list", d, false},
	} {
		if err := engine.VerifyCreator(chain, sealedBy(cp, tt.creator)); (err == nil) != tt.ok {
			t.Errorf("%s: VerifyCreator = %v, want ok %v", tt.name, err, tt.ok)
		}
		h := types.CopyHeader(cp)
		h.Difficulty = engine.calcDifficulty(addrs[tt.creator], chain.CurrentHeader(), ExtractValidatorsFromCheckpointHeader(chain.GetHeaderByNumber(0)))
		err := engine.verifySeal(chain, sealedBy(h, tt.creator), nil, false)
		if tt.ok && err != nil {
			t.Errorf("%s: verifySeal = %v, want nil", tt.name, err)
		}
		if !tt.ok && !errors.Is(err, errUnauthorizedSigner) {
			t.Errorf("%s: verifySeal = %v, want %v", tt.name, err, errUnauthorizedSigner)
		}
	}

	// Block 11 on the checkpoint: D is in the snapshot's signers, but penalized.
	chain.headers = append(chain.headers, sealedBy(cp, a))
	parent := chain.CurrentHeader()
	block := func(creator int) *types.Header {
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(checkpoint + 1),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + chain.config.Posv.Period, Extra: make([]byte, ExtraVanity+ExtraSeal),
			Difficulty: engine.calcDifficulty(addrs[creator], parent, list), Posv: true}
		return sealedBy(h, creator)
	}
	snap, err := engine.snapshot(chain, checkpoint, parent.Hash(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap.Signers[addrs[d]]; !ok {
		t.Fatal("D not in the snapshot's signers: the test does not cover a penalized signer")
	}
	for _, tt := range []struct {
		name    string
		creator int
		ok      bool
	}{
		{"block by B, a validator", b, true},
		{"block by D, penalized at the checkpoint", d, false},
		{"block by C, no longer elected", c, false},
	} {
		h := block(tt.creator)
		if err := engine.VerifyCreator(chain, h); (err == nil) != tt.ok {
			t.Errorf("%s: VerifyCreator = %v, want ok %v", tt.name, err, tt.ok)
		}
		err := engine.VerifyHeader(chain, h, false) // as the import checks it
		if tt.ok && err != nil {
			t.Errorf("%s: VerifyHeader = %v, want nil", tt.name, err)
		}
		if !tt.ok && !errors.Is(err, errUnauthorizedSigner) {
			t.Errorf("%s: VerifyHeader = %v, want %v", tt.name, err, errUnauthorizedSigner)
		}
	}
}

// Check that Seal adds the attestor signature when the creator is its own assigned
// attestor, since no other node will attest the block, and leaves it to the
// assigned attestor otherwise.
func TestSealSelfAttests(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 3)
	addrs := make([]common.Address, 3)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	b, c := addrs[1], addrs[2]

	tests := []struct {
		name         string
		pairs        map[common.Address]common.Address
		pairsErr     error
		wantAttestor bool
	}{
		{"creator is its own attestor", map[common.Address]common.Address{b: b}, nil, true},
		{"another validator attests", map[common.Address]common.Address{b: c}, nil, false},
		{"pairs unavailable", nil, errors.New("no pairs"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := makeCheckpointTestChain(t, keys)
			epoch := chain.config.Posv.Epoch
			engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
			engine.SetBackend(sealTestBackend{pairs: tt.pairs, pairsErr: tt.pairsErr})
			if err := engine.SetCheckpointSigners(chain, chain.GetHeaderByNumber(epoch-chain.config.Posv.Gap), addrs); err != nil {
				t.Fatal(err)
			}
			// Checkpoint `epoch`, created by a, listing every signer.
			parent := chain.CurrentHeader()
			extra := make([]byte, ExtraVanity)
			for _, addr := range addrs {
				extra = append(extra, addr.Bytes()...)
			}
			extra = append(extra, make([]byte, ExtraSeal)...)
			checkpoint := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(epoch),
				GasLimit: params.GenesisGasLimit, Time: parent.Time + chain.config.Posv.Period, Difficulty: big.NewInt(1), Extra: extra, Posv: true}
			sig, err := crypto.Sign(SealHash(checkpoint).Bytes(), keys[0])
			if err != nil {
				t.Fatal(err)
			}
			copy(checkpoint.Extra[len(checkpoint.Extra)-ExtraSeal:], sig)
			chain.headers = append(chain.headers, checkpoint)

			// b seals the first block after the checkpoint, where an attestor is required.
			engine.Authorize(b, func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
				return crypto.Sign(crypto.Keccak256(data), keys[1])
			})
			header := &types.Header{ParentHash: checkpoint.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(epoch + 1),
				GasLimit: params.GenesisGasLimit, Time: checkpoint.Time + chain.config.Posv.Period,
				Extra: make([]byte, ExtraVanity+ExtraSeal), Posv: true}
			header.Difficulty = engine.CalcDifficulty(chain, header.Time, checkpoint)
			results := make(chan *types.Block, 1)
			if err := engine.Seal(chain, types.NewBlockWithHeader(header), results, make(chan struct{})); err != nil {
				t.Fatal(err)
			}
			var sealed *types.Block
			select {
			case sealed = <-results:
			case <-time.After(5 * time.Second):
				t.Fatal("no sealed block")
			}
			if creator, err := engine.Author(sealed.Header()); err != nil || creator != b {
				t.Fatalf("creator = %v (err %v), want %v", creator.Hex(), err, b.Hex())
			}
			if !tt.wantAttestor {
				if len(sealed.Header().Attestor) != 0 {
					t.Fatalf("attestor signature = %x, want none", sealed.Header().Attestor)
				}
				return
			}
			attestor, err := engine.Attestor(sealed.Header())
			if err != nil || attestor != b {
				t.Fatalf("attestor = %v (err %v), want %v", attestor.Hex(), err, b.Hex())
			}
			// Every node, the creator included, verifies the block before importing it.
			if err := engine.VerifyHeader(chain, sealed.Header(), true); err != nil {
				t.Fatalf("self-attested block fails verification: %v", err)
			}
		})
	}
}

// sealTestBackend is checkpointTestBackend with fixed creator-attestor pairs.
type sealTestBackend struct {
	checkpointTestBackend
	pairs    map[common.Address]common.Address
	pairsErr error
}

func (b sealTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	return b.pairs, 0, b.pairsErr
}

// checkpointTestChain is an in-memory canonical header chain.
type checkpointTestChain struct {
	config  *params.ChainConfig
	headers []*types.Header
}

// Build an in-memory chain with epoch 10 and gap 2, up to the block before the
// first checkpoint. Genesis lists the signers, and block n is sealed by
// signers[(n-1) % len(signers)].
func makeCheckpointTestChain(t *testing.T, signers []*ecdsa.PrivateKey) *checkpointTestChain {
	t.Helper()
	posvConfig := &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2}
	chain := &checkpointTestChain{config: &params.ChainConfig{
		ChainID: big.NewInt(1337),
		Posv:    posvConfig,
		Viction: &params.VictionConfig{},
	}}
	extra := make([]byte, ExtraVanity)
	for _, key := range signers {
		extra = append(extra, crypto.PubkeyToAddress(key.PublicKey).Bytes()...)
	}
	extra = append(extra, make([]byte, ExtraSeal)...)
	parent := &types.Header{Number: big.NewInt(0), GasLimit: params.GenesisGasLimit,
		Difficulty: big.NewInt(1), UncleHash: types.CalcUncleHash(nil), Extra: extra, Posv: true}
	chain.headers = append(chain.headers, parent)
	for n := uint64(1); n < posvConfig.Epoch; n++ {
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(n),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + posvConfig.Period, Difficulty: big.NewInt(1),
			Extra: make([]byte, ExtraVanity+ExtraSeal), Posv: true}
		sig, err := crypto.Sign(SealHash(h).Bytes(), signers[(n-1)%uint64(len(signers))])
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[ExtraVanity:], sig)
		chain.headers = append(chain.headers, h)
		parent = h
	}
	return chain
}

func (c *checkpointTestChain) Config() *params.ChainConfig  { return c.config }
func (c *checkpointTestChain) CurrentHeader() *types.Header { return c.headers[len(c.headers)-1] }
func (c *checkpointTestChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if h := c.GetHeaderByNumber(number); h != nil && h.Hash() == hash {
		return h
	}
	return nil
}
func (c *checkpointTestChain) GetHeaderByNumber(number uint64) *types.Header {
	if number < uint64(len(c.headers)) {
		return c.headers[number]
	}
	return nil
}
func (c *checkpointTestChain) GetHeaderByHash(hash common.Hash) *types.Header {
	for _, h := range c.headers {
		if h.Hash() == hash {
			return h
		}
	}
	return nil
}
func (c *checkpointTestChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if h := c.GetHeader(hash, number); h != nil {
		return types.NewBlockWithHeader(h)
	}
	return nil
}

// checkpointTestBackend returns a fixed contract set and penalties, and no attestors.
type checkpointTestBackend struct {
	validators []common.Address // validator contract at the gap block
	penalties  []common.Address
}

func (checkpointTestBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig, *state.StateDB) ([]int64, error) {
	return nil, nil
}
func (checkpointTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	return nil, 0, nil
}
func (checkpointTestBackend) PosvGetEpochRewards(*types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB, log.Logger) (*EpochReward, error) {
	return nil, nil
}
func (checkpointTestBackend) PosvDistributeEpochRewards(*types.Header, *EpochReward, *state.StateDB) error {
	return nil
}
func (b checkpointTestBackend) PosvGetPenalties(*types.Header, []common.Address, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB) ([]common.Address, error) {
	return b.penalties, nil
}
func (b checkpointTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return b.validators, nil
}

func hexToBytes(t *testing.T, s string) []byte {
	t.Helper()
	s = strings.TrimPrefix(strings.TrimSpace(s), "0x")
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func makePosvTestHeader(t *testing.T, extra []byte) *types.Header {
	t.Helper()
	var nonce types.BlockNonce
	copy(nonce[:], hexToBytes(t, "0x0000000000000000"))
	txRoot := common.HexToHash("0x56e81f171bcc55a6ff8345e692c0f86e5b48e01b996cadc001622fb5e363b421")
	// Block #51 (eth_getBlockByNumber) — parent is block #50 hash.
	return &types.Header{
		ParentHash:  common.HexToHash("0xf557c07658283f4a322036e7e20ae742e81eb7bd9dd1b9508727673d85573879"),
		UncleHash:   common.HexToHash("0x1dcc4de8dec75d7aab85b567b6ccd41ad312451b948a7413f0a142fd40d49347"),
		Coinbase:    common.Address{},
		Root:        common.HexToHash("0xb983832d94d09fd8dba0b91b6783cb317304f70918525b2fa230b3ad9060fdc6"),
		TxHash:      txRoot,
		ReceiptHash: txRoot,
		Bloom:       types.Bloom{},
		Difficulty:  big.NewInt(5),
		Number:      big.NewInt(51),
		GasLimit:    4939809,
		GasUsed:     0,
		Time:        1776051109,
		Extra:       extra,
		MixDigest:   common.Hash{},
		Nonce:       nonce,
	}
}

// forkTestChain is an in-memory chain that also stores side-chain headers.
type forkTestChain struct {
	config *params.ChainConfig
	canon  []common.Hash // canonical hash by number
	byHash map[common.Hash]*types.Header
}

func (c *forkTestChain) Config() *params.ChainConfig { return c.config }
func (c *forkTestChain) CurrentHeader() *types.Header {
	return c.byHash[c.canon[len(c.canon)-1]]
}
func (c *forkTestChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if h := c.byHash[hash]; h != nil && h.Number.Uint64() == number {
		return h
	}
	return nil
}
func (c *forkTestChain) GetHeaderByNumber(number uint64) *types.Header {
	if number < uint64(len(c.canon)) {
		return c.byHash[c.canon[number]]
	}
	return nil
}
func (c *forkTestChain) GetHeaderByHash(hash common.Hash) *types.Header {
	return c.byHash[hash]
}
func (c *forkTestChain) GetAncestor(hash common.Hash, number, ancestor uint64, _ *uint64) (common.Hash, uint64) {
	for ; ancestor > 0; ancestor-- {
		h := c.GetHeader(hash, number)
		if h == nil {
			return common.Hash{}, 0
		}
		hash, number = h.ParentHash, number-1
	}
	return hash, number
}
func (c *forkTestChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if h := c.GetHeader(hash, number); h != nil {
		return types.NewBlockWithHeader(h)
	}
	return nil
}

// Store headers, and make them the canonical chain up to the last one if canonical is set.
func (c *forkTestChain) add(canonical bool, headers ...*types.Header) {
	for _, h := range headers {
		c.byHash[h.Hash()] = h
		if canonical {
			c.canon = append(c.canon[:h.Number.Uint64()], h.Hash())
		}
	}
}

// Build a chain with epoch 10 and gap 2 whose genesis lists the signers of keys.
func makeForkTestChain(t *testing.T, keys []*ecdsa.PrivateKey) *forkTestChain {
	t.Helper()
	chain := &forkTestChain{config: &params.ChainConfig{ChainID: big.NewInt(1337), Posv: &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2},
		Viction: &params.VictionConfig{PenaltyEpochCount: 1}}, byHash: make(map[common.Hash]*types.Header)}
	extra := make([]byte, ExtraVanity)
	for _, key := range keys {
		extra = append(extra, crypto.PubkeyToAddress(key.PublicKey).Bytes()...)
	}
	genesis := &types.Header{Number: big.NewInt(0), GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		UncleHash: types.CalcUncleHash(nil), Extra: append(extra, make([]byte, ExtraSeal)...), Posv: true}
	chain.add(true, genesis)
	return chain
}

// Build the header after parent sealed by key. salt makes headers of competing forks
// differ. A checkpoint lists validators and penalties.
func makeForkTestHeader(t *testing.T, parent *types.Header, key *ecdsa.PrivateKey, salt byte, validators, penalties []common.Address, difficulty *big.Int) *types.Header {
	t.Helper()
	extra := make([]byte, ExtraVanity)
	extra[0] = salt
	for _, v := range validators {
		extra = append(extra, v.Bytes()...)
	}
	h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).Add(parent.Number, common.Big1),
		GasLimit: params.GenesisGasLimit, Time: parent.Time + 2, Difficulty: difficulty, Extra: append(extra, make([]byte, ExtraSeal)...),
		Penalties: EncodePenaltiesForHeader(penalties), Posv: true}
	if h.Difficulty == nil {
		h.Difficulty = big.NewInt(1)
	}
	sig, err := crypto.Sign(SealHash(h).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
	return h
}

// Extend parent by n headers sealed in turn by keys. The checkpoint, if reached, lists
// validators and penalties.
func extendForkTestChain(t *testing.T, parent *types.Header, n int, keys []*ecdsa.PrivateKey, salt byte, validators, penalties []common.Address) []*types.Header {
	t.Helper()
	headers := make([]*types.Header, n)
	for i := range headers {
		var vs, ps []common.Address
		if (parent.Number.Uint64()+1)%10 == 0 {
			vs, ps = validators, penalties
		}
		headers[i] = makeForkTestHeader(t, parent, keys[(parent.Number.Uint64())%uint64(len(keys))], salt, vs, ps, nil)
		parent = headers[i]
	}
	return headers
}

// Check that Ancestry finds every ancestor on the header's own path: canonical,
// side chain, a new header, a batch of unstored parents, and nothing past a missing
// ancestor. A header extending the canonical chain walks only its parent.
func TestAncestryFollowsTheHeaderPath(t *testing.T) {
	key, _ := crypto.GenerateKey()
	keys := []*ecdsa.PrivateKey{key}
	chain := makeForkTestChain(t, keys)
	genesis := chain.CurrentHeader()
	x := extendForkTestChain(t, genesis, 12, keys, 'x', nil, nil) // canonical #1..#12
	chain.add(true, x...)
	y := extendForkTestChain(t, x[5], 6, keys, 'y', nil, nil) // side #7..#12, forked after #6
	chain.add(false, y...)
	z := extendForkTestChain(t, y[1], 4, keys, 'z', nil, nil) // #9..#12 off y's #8, not stored
	orphan := makeForkTestHeader(t, makeForkTestHeader(t, x[11], key, 'o', nil, nil, nil), key, 'o', nil, nil, nil)

	canon := func(n uint64) *types.Header { return chain.byHash[chain.canon[n]] }
	pathOf := func(top *types.Header, side map[uint64]*types.Header) func(uint64) *types.Header {
		return func(n uint64) *types.Header {
			if n == top.Number.Uint64() {
				return top
			}
			if h, ok := side[n]; ok {
				return h
			}
			return canon(n)
		}
	}
	ySide := map[uint64]*types.Header{7: y[0], 8: y[1], 9: y[2], 10: y[3], 11: y[4]}
	zSide := map[uint64]*types.Header{7: y[0], 8: y[1], 9: z[0], 10: z[1], 11: z[2]}
	xNew := makeForkTestHeader(t, x[11], key, 'n', nil, nil, nil)
	yNew := makeForkTestHeader(t, y[5], key, 'n', nil, nil, nil)

	for _, tt := range []struct {
		name    string
		header  *types.Header
		parents []*types.Header
		want    func(uint64) *types.Header
	}{
		{"canonical header", x[11], nil, pathOf(x[11], nil)},
		{"side-chain header", y[5], nil, pathOf(y[5], ySide)},
		{"new header on the canonical head", xNew, nil, pathOf(xNew, map[uint64]*types.Header{12: x[11]})},
		{"new header on the side head", yNew, nil, pathOf(yNew, map[uint64]*types.Header{7: y[0], 8: y[1], 9: y[2], 10: y[3], 11: y[4], 12: y[5]})},
		{"batch of unstored parents ending at the parent", z[3], z[:3], pathOf(z[3], zSide)},
		{"batch of unstored parents ending at the header", z[3], z, pathOf(z[3], zSide)},
		{"parents not reaching the header are ignored", y[5], z[:2], pathOf(y[5], ySide)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAncestry(chain, tt.header, tt.parents)
			for n := uint64(0); n <= tt.header.Number.Uint64(); n++ {
				if got, want := a.GetHeaderByNumber(n), tt.want(n); got == nil || got.Hash() != want.Hash() {
					t.Fatalf("header #%d = %v, want %x", n, got, want.Hash())
				}
			}
			if got := a.GetHeaderByNumber(tt.header.Number.Uint64() + 1); got != nil {
				t.Errorf("header above the top = #%d, want nil", got.Number)
			}
		})
	}
	t.Run("missing ancestor", func(t *testing.T) {
		a := NewAncestry(chain, orphan, nil)
		if got := a.GetHeaderByNumber(orphan.Number.Uint64()); got != orphan {
			t.Fatal("top header not returned")
		}
		for n := uint64(0); n < orphan.Number.Uint64(); n++ {
			if got := a.GetHeaderByNumber(n); got != nil {
				t.Fatalf("header #%d = %x past a missing parent, want nil", n, got.Hash())
			}
		}
	})
}

// forkTestBackend reports no penalties or attestors, and the contract validators of the
// gap block by its hash.
type forkTestBackend struct {
	checkpointTestBackend
	validators map[common.Hash][]common.Address
}

func (b forkTestBackend) PosvGetValidators(header *types.Header, _ *params.ChainConfig, _ *params.VictionConfig, _ consensus.ChainReader) ([]common.Address, error) {
	if vs, ok := b.validators[header.Hash()]; ok {
		return vs, nil
	}
	return nil, errors.New("no validators for this gap block")
}

// forkCheckpointTest is a canonical chain X and a side chain Y forked after #7, whose gap
// blocks #8 elect different validators: X elects [A B C], Y elects [A B D].
type forkCheckpointTest struct {
	chain      *forkTestChain
	keys       []*ecdsa.PrivateKey // A, B, C, D
	a, b, c, d common.Address
	x, y       []*types.Header // #8..#10 of each fork
	xSet, ySet []common.Address
	backend    forkTestBackend
}

func newForkCheckpointTest(t *testing.T) *forkCheckpointTest {
	t.Helper()
	f := &forkCheckpointTest{keys: make([]*ecdsa.PrivateKey, 4)}
	for i := range f.keys {
		f.keys[i], _ = crypto.GenerateKey()
	}
	addr := func(i int) common.Address { return crypto.PubkeyToAddress(f.keys[i].PublicKey) }
	f.a, f.b, f.c, f.d = addr(0), addr(1), addr(2), addr(3)
	f.xSet, f.ySet = sortAddresses(f.a, f.b, f.c), sortAddresses(f.a, f.b, f.d)
	f.chain = makeForkTestChain(t, f.keys) // genesis lists all four, unlike either fork's election
	common7 := extendForkTestChain(t, f.chain.CurrentHeader(), 7, f.keys[:3], 'c', nil, nil)
	f.chain.add(true, common7...)
	f.x = extendForkTestChain(t, common7[6], 3, f.keys[:3], 'x', f.xSet, nil)
	f.y = extendForkTestChain(t, common7[6], 3, f.keys[:3], 'y', f.ySet, nil)
	f.backend = forkTestBackend{validators: map[common.Hash][]common.Address{f.x[0].Hash(): f.xSet, f.y[0].Hash(): f.ySet}}
	return f
}

// Return an engine whose gap snapshots hold each fork's election, as UpdateValidators
// stores them, or none at all.
func (f *forkCheckpointTest) engine(t *testing.T, withElections bool) *Posv {
	t.Helper()
	engine := New(f.chain.config.Posv, rawdb.NewMemoryDatabase())
	engine.SetBackend(f.backend)
	if withElections {
		for _, e := range []struct {
			gap *types.Header
			set []common.Address
		}{{f.x[0], f.xSet}, {f.y[0], f.ySet}} {
			if f.chain.byHash[e.gap.Hash()] == nil {
				continue
			}
			if err := engine.SetCheckpointSigners(f.chain, e.gap, e.set); err != nil {
				t.Fatal(err)
			}
		}
	}
	return engine
}

func sortAddresses(addrs ...common.Address) []common.Address {
	out := append([]common.Address(nil), addrs...)
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// Check that a checkpoint is verified against the gap block and earlier checkpoints of
// its own fork, whichever fork is canonical: through the gap snapshot, through the state
// fallback, and for a batch whose gap block is not stored yet.
func TestVerifyValidatorsOnForkCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		name          string
		canonicalY    bool // Y canonical, X side, else the reverse
		stored        bool // fork #8 and #9 stored, else passed as a batch
		withElections bool // gap snapshots stored, else the state fallback is used
	}{
		{"side fork, gap snapshot", false, true, true},
		{"side fork, state fallback", false, true, false},
		{"side fork, batch", false, false, false},
		{"other fork canonical, gap snapshot", true, true, true},
		{"other fork canonical, state fallback", true, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newForkCheckpointTest(t)
			canonical, side, canonicalSet := f.x, f.y, f.xSet
			if tt.canonicalY {
				canonical, side, canonicalSet = f.y, f.x, f.ySet
			}
			f.chain.add(true, canonical...)
			var parents []*types.Header
			if tt.stored {
				f.chain.add(false, side[:2]...)
			} else {
				parents = side[:2]
			}
			engine := f.engine(t, tt.withElections)
			if err := engine.verifyValidators(f.chain, side[2], parents, nil); err != nil {
				t.Errorf("side checkpoint listing its own election: %v", err)
			}
			// The same checkpoint listing the canonical fork's election is refused.
			wrong := makeForkTestHeader(t, side[1], f.keys[0], 'w', canonicalSet, nil, nil)
			if err := engine.verifyValidators(f.chain, wrong, parents, nil); err == nil {
				t.Errorf("side checkpoint listing the other fork's election %v accepted", canonicalSet)
			}
		})
	}
}

// Check that a block after a fork's checkpoint is authorized by that checkpoint, not by
// the canonical one of the same number: D, elected only on Y, may seal after Y's
// checkpoint, and C, elected only on X, may not, whichever fork is canonical.
func TestVerifyHeaderAfterForkCheckpoint(t *testing.T) {
	for _, canonicalY := range []bool{false, true} {
		f := newForkCheckpointTest(t)
		canonical, side := f.x, f.y
		allowed, refused := f.keys[3], f.keys[2] // D on Y, C off Y
		if canonicalY {
			canonical, side = f.y, f.x
			allowed, refused = f.keys[2], f.keys[3]
		}
		f.chain.add(true, canonical...)
		f.chain.add(false, side...)
		engine := f.engine(t, true)
		checkpoint := side[2]
		next := func(key *ecdsa.PrivateKey) *types.Header {
			creator := crypto.PubkeyToAddress(key.PublicKey)
			difficulty := engine.calcDifficulty(creator, checkpoint, ExtractValidatorsFromCheckpointHeader(checkpoint))
			return makeForkTestHeader(t, checkpoint, key, 's', nil, nil, difficulty)
		}
		if err := engine.VerifyHeader(f.chain, next(allowed), false); err != nil {
			t.Errorf("canonical Y %v: block by a validator of its fork's checkpoint refused: %v", canonicalY, err)
		}
		if err := engine.VerifyHeader(f.chain, next(refused), false); err == nil {
			t.Errorf("canonical Y %v: block by a validator only of the other fork's checkpoint accepted", canonicalY)
		}
	}
}

// Check that a checkpoint drops the validators penalized at the previous checkpoint of
// its own fork, when the forks split more than an epoch before it: Y penalized C at #10,
// X did not.
func TestVerifyValidatorsUsesForkPreviousPenalties(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	addr := func(i int) common.Address { return crypto.PubkeyToAddress(keys[i].PublicKey) }
	all := sortAddresses(addr(0), addr(1), addr(2))
	withoutC := sortAddresses(addr(0), addr(1))
	genesis := makeForkTestChain(t, keys).CurrentHeader()
	common5 := extendForkTestChain(t, genesis, 5, keys[:3], 'c', nil, nil)
	x := extendForkTestChain(t, common5[4], 15, keys[:3], 'x', all, nil)                               // #6..#20, #10 penalizes nobody
	y := extendForkTestChain(t, common5[4], 4, keys[:3], 'y', nil, nil)                                // #6..#9
	y = append(y, makeForkTestHeader(t, y[3], keys[0], 'y', withoutC, []common.Address{addr(2)}, nil)) // #10 penalizes C
	y = append(y, extendForkTestChain(t, y[4], 10, keys[:3], 'y', withoutC, nil)...)                   // #11..#20, #20 lists [A B]

	for _, canonicalY := range []bool{false, true} {
		chain := makeForkTestChain(t, keys)
		chain.add(true, common5...)
		canonical, side := x, y
		if canonicalY {
			canonical, side = y, x
		}
		chain.add(true, canonical...)
		chain.add(false, side...)
		engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
		engine.SetBackend(forkTestBackend{})
		for _, gap := range []*types.Header{x[12], y[12]} { // #18
			if err := engine.SetCheckpointSigners(chain, gap, all); err != nil {
				t.Fatal(err)
			}
		}
		if err := engine.verifyValidators(chain, y[14], nil, nil); err != nil {
			t.Errorf("canonical Y %v: Y #20 without the validator Y penalized at #10 refused: %v", canonicalY, err)
		}
		if err := engine.verifyValidators(chain, x[14], nil, nil); err != nil {
			t.Errorf("canonical Y %v: X #20 with every validator refused: %v", canonicalY, err)
		}
	}
}

// stateFallbackTestBackend returns the validators read from state at each block number,
// or the error of a failed read.
type stateFallbackTestBackend struct {
	checkpointTestBackend
	validators map[uint64][]common.Address
	readErrs   map[uint64]error
	penaltyErr error
}

func (b stateFallbackTestBackend) PosvGetPenalties(h *types.Header, v []common.Address, c *params.ChainConfig, pc *params.PosvConfig, vc *params.VictionConfig, cr consensus.ChainReader, statedb *state.StateDB) ([]common.Address, error) {
	if b.penaltyErr != nil {
		return nil, b.penaltyErr
	}
	return b.checkpointTestBackend.PosvGetPenalties(h, v, c, pc, vc, cr, statedb)
}

func (b stateFallbackTestBackend) PosvGetValidators(header *types.Header, _ *params.ChainConfig, _ *params.VictionConfig, _ consensus.ChainReader) ([]common.Address, error) {
	number := header.Number.Uint64()
	return b.validators[number], b.readErrs[number]
}

// Check that a checkpoint the gap snapshot rejects is accepted only when the validators
// read from state confirm it. Without a list from state, it is invalid when the recorded gap
// election or a state read listing no validators refutes it, and otherwise rejected with
// ErrCheckpointDataUnavailable.
func TestVerifyValidatorsStateFallback(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	addr := func(i int) common.Address { return crypto.PubkeyToAddress(keys[i].PublicKey) }
	elected := sortAddresses(addr(0), addr(1), addr(2)) // genesis signers, kept by the gap snapshot
	other := sortAddresses(addr(0), addr(1), addr(3))
	errStateRead := errors.New("state read failed")
	readFails := map[uint64]error{8: errStateRead, 9: errStateRead}

	for _, tt := range []struct {
		name       string
		listed     []common.Address // validators listed by checkpoint #10
		penalties  []common.Address // penalties computed for the checkpoint, which lists none
		validators map[uint64][]common.Address
		readErrs   map[uint64]error
		gap        uint64
		exact      bool // the election of gap block #8 is recorded
		penaltyErr error
		want       error
	}{
		{"snapshot confirms the list", elected, nil, nil, nil, 2, false, nil, nil},
		{"state at the gap block confirms the list", other, nil, map[uint64][]common.Address{8: other}, nil, 2, false, nil, nil},
		{"state at a later block confirms the list", other, nil, map[uint64][]common.Address{9: other}, nil, 2, false, nil, nil},
		{"state lists other validators", other, nil, map[uint64][]common.Address{8: elected}, nil, 2, false, nil, errInvalidCheckpointValidators},
		{"state lists no validators", other, nil, nil, nil, 2, false, nil, errInvalidCheckpointValidators},
		{"state read fails, then lists no validators", other, nil, nil, map[uint64]error{8: errStateRead}, 2, false, nil, errInvalidCheckpointValidators},
		{"snapshot rejects the penalties, state lists no validators", elected, []common.Address{addr(2)}, nil, nil, 2, false, nil, errInvalidCheckpointPenalties},
		{"exact election refutes, state read fails at every block", other, nil, nil, readFails, 2, true, nil, errInvalidCheckpointValidators},
		{"exact election refutes, a later state confirms the list", other, nil, map[uint64][]common.Address{9: other}, map[uint64]error{8: errStateRead}, 2, true, nil, errInvalidCheckpointValidators},
		{"derived snapshot only, state read fails at every block", other, nil, nil, readFails, 2, false, nil, ErrCheckpointDataUnavailable},
		{"no block to read between gap and checkpoint", other, nil, nil, nil, 0, false, nil, ErrCheckpointDataUnavailable},
		{"exact election, penalties cannot be read", elected, nil, nil, readFails, 2, true, errStateRead, ErrCheckpointDataUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			chain := makeCheckpointTestChain(t, keys[:3])
			chain.config.Posv.Gap = tt.gap
			db := rawdb.NewMemoryDatabase()
			if tt.exact {
				if err := WriteElection(db, chain.GetHeaderByNumber(8).Hash(), elected); err != nil {
					t.Fatal(err)
				}
			}
			engine := New(chain.config.Posv, db)
			backend := stateFallbackTestBackend{checkpointTestBackend{penalties: tt.penalties}, tt.validators, tt.readErrs, tt.penaltyErr}
			engine.SetBackend(backend)
			checkpoint := makeForkTestHeader(t, chain.CurrentHeader(), keys[0], 0, tt.listed, nil, nil)

			err := engine.verifyValidators(chain, checkpoint, nil, nil)
			if !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
				t.Fatalf("checkpoint listing %v: err = %v, want %v", tt.listed, err, tt.want)
			}
			if tt.want != ErrCheckpointDataUnavailable && errors.Is(err, ErrCheckpointDataUnavailable) {
				t.Fatalf("err = %v, want no data-unavailable", err)
			}
		})
	}
}

// Check that VerifyHeader, used by the fetcher, and VerifyHeaders, used by the import,
// reject a checkpoint whose list neither the gap snapshot nor the state confirms.
func TestVerifyHeaderRejectsCheckpointWithoutStateValidators(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	chain := makeCheckpointTestChain(t, keys[:3])
	parent := chain.CurrentHeader()
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	engine.SetBackend(stateFallbackTestBackend{}) // state lists no validators
	creator := crypto.PubkeyToAddress(keys[0].PublicKey)
	difficulty := engine.calcDifficulty(creator, parent, ExtractValidatorsFromCheckpointHeader(chain.GetHeaderByNumber(0)))
	withOutsider := sortAddresses(creator, crypto.PubkeyToAddress(keys[3].PublicKey))
	checkpoint := makeForkTestHeader(t, parent, keys[0], 0, withOutsider, nil, difficulty)

	if err := engine.VerifyHeader(chain, checkpoint, false); !errors.Is(err, errInvalidCheckpointValidators) {
		t.Errorf("VerifyHeader = %v, want %v", err, errInvalidCheckpointValidators)
	}
	_, results := engine.VerifyHeaders(chain, []*types.Header{checkpoint}, []bool{false})
	if err := <-results; !errors.Is(err, errInvalidCheckpointValidators) {
		t.Errorf("VerifyHeaders = %v, want %v", err, errInvalidCheckpointValidators)
	}
}

// Check that a checkpoint that cannot be checked from local data is rejected by VerifyHeader,
// VerifyHeaders and VerifyCheckpoint with ErrCheckpointDataUnavailable and is not cached as verified.
func TestVerifyHeaderCheckpointDataUnavailableNotCached(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	chain := makeCheckpointTestChain(t, keys[:3])
	parent := chain.CurrentHeader()
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	errStateRead := errors.New("state read failed")
	engine.SetBackend(stateFallbackTestBackend{readErrs: map[uint64]error{8: errStateRead, 9: errStateRead}})
	creator := crypto.PubkeyToAddress(keys[0].PublicKey)
	difficulty := engine.calcDifficulty(creator, parent, ExtractValidatorsFromCheckpointHeader(chain.GetHeaderByNumber(0)))
	withOutsider := sortAddresses(creator, crypto.PubkeyToAddress(keys[3].PublicKey))
	checkpoint := makeForkTestHeader(t, parent, keys[0], 0, withOutsider, nil, difficulty)

	if err := engine.VerifyHeader(chain, checkpoint, false); !errors.Is(err, ErrCheckpointDataUnavailable) {
		t.Errorf("VerifyHeader = %v, want %v", err, ErrCheckpointDataUnavailable)
	}
	_, results := engine.VerifyHeaders(chain, []*types.Header{checkpoint}, []bool{false})
	if err := <-results; !errors.Is(err, ErrCheckpointDataUnavailable) {
		t.Errorf("VerifyHeaders = %v, want %v", err, ErrCheckpointDataUnavailable)
	}
	if err := engine.VerifyCheckpoint(chain, checkpoint, nil); !errors.Is(err, ErrCheckpointDataUnavailable) {
		t.Errorf("VerifyCheckpoint = %v, want %v", err, ErrCheckpointDataUnavailable)
	}
	if _, ok := engine.verifiedBlocks.Get(checkpoint.Hash()); ok {
		t.Error("unverifiable checkpoint cached as verified")
	}
}
