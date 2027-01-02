// Generic material of the native model viewer: three.js r186's MeshStandardMaterial under the React viewer's
// ambient, hemisphere and two directional lights, its RoomEnvironment image-based light and tone mapping,
// with the texture decoding the React viewer applied to DDS maps. Toon Shadows selects the game's material,
// outline hull and shadow map. See model_viewer_toon.go for shader references.
#pragma pack_matrix(row_major)

static const float PI = 3.14159265359;

cbuffer Frame : register(b0) {
    float4x4 viewProj;
    float4x4 world;
    float4 eye;
    float4 keyLight;    // xyz: direction towards the light, w: intensity
    float4 fillLight;
    float4 skyLight;    // rgb: hemisphere sky colour times intensity
    float4 groundLight;
    float4 shading;     // x: ambient intensity, y: environment intensity, z: exposure, w: tone mapping
    float4 surface;     // x: metalness, y: roughness, z: grid preview, w: floor units per metre
    float4 envSH[9];    // x: radiance SH coefficient
    float4 envLevels[11]; // xyz: share of SH bands 0-2 kept at each PMREM roughness level
    float4x4 view;
    float4x4 proj;
    float4x4 shadowViewProj;
    float4 toonLight;   // xyz: direction towards the key light, w: TOON_* shading, 0 without toon
    float4 toonShadow;  // x: 1 while receiving the shadow map, y: depth bias, z: normal bias, w: map size
    float4 toonParams[3]; // the profile's shading values, laid out as viewerToonParams in model_viewer_toon.go
    float4 toonState;     // x: 2.414 tan(fov / 2), y: GIMI daytime, z: GIMI face light map, w: GIMI face shadow
    float4 efmiLight;       // rgb: key light, w: rim light count
    float4 efmiSkinLight;   // rgb: skin key light, w: ambient
    float4 efmiShadowTint;
    float4 efmiSkinShadowTint;
    float4 efmiRimLights[12];
    float4 viewport;    // xy: logical viewport size, zw: rasterized size within the depth texture
};

cbuffer Mesh : register(b1) {
    float4 tint;
    float4 faceForward; // xyz: mean normal of a face mesh in model space, w: GIMI ramp row of the face
    uint flags;
    uint normalMode;
    uint characterUse;  // CHARACTER_* bits, 0 without the character's material values
    float morphWeight;  // share of the next animation frame's geometry the vertices move towards
    float4 efmiFaceRight;
    float4 efmiCutout; // cutoff, atlas tile XY, UV1 flag
    float characterScale;
    uint recordMorph; // 1: normalized directions, 2: linear directions
    uint expressionTile; // one-based cell in Aha's 4 x 4 expression atlas
    uint eyeSpecular;
    float4 matCaps[3];  // blend mode, opacity, strength, mask opacity
    uint matCapMasks;
    uint matCapSRGB;
    float offsetY;
    uint wwmiFTM;
    float4 materialFinish;
};

// The character's stock material values, laid out as characterMaterial in model_viewer_character_material.go, which
// the shaders read only under characterUse.
cbuffer Character : register(b3) {
    float4 character[24];
};

static const uint CHARACTER_VALUES = 1;
static const uint CHARACTER_LIGHT_AREA = 2;
static const uint CHARACTER_OUTLINE = 4;
static const uint CHARACTER_SHADOW = 8;
static const uint CHARACTER_SHALLOW = 16;

static const uint FLAG_DIFFUSE = 1;
static const uint FLAG_DIFFUSE_SRGB = 2;
static const uint FLAG_MAP_BC4 = 4;
static const uint FLAG_MAP_SIGNED = 8;
static const uint FLAG_INVERT_ALPHA = 16;
static const uint FLAG_COVERAGE = 32;
static const uint FLAG_NORMAL_MAP = 64;
static const uint FLAG_CUTOUT = 128;
static const uint FLAG_VERTEX_TANGENT = 256;
static const uint FLAG_FACE = 512;
static const uint FLAG_VERTEX_COLOR = 1024;
static const uint FLAG_EMISSION = 2048;
static const uint FLAG_LIGHT_MAP = 4096;
// The body shape editor's heatmap: the vertex colour, stored sRGB-encoded, is the albedo.
static const uint FLAG_OVERLAY_COLOR = 8192;
static const uint FLAG_HAIR = 16384;
static const uint FLAG_EYE = 32768;
static const uint FLAG_UV1 = 65536;
static const uint FLAG_MATERIAL_MAP = 131072;
static const uint FLAG_DATA_MAP = 262144;
static const uint FLAG_HIGHLIGHT_MAP = 524288;
static const uint FLAG_RAMP_MAP = 1048576;
// The light map is a direct BC4 or signed texture, as FLAG_MAP_BC4 and FLAG_MAP_SIGNED mark the diffuse.
static const uint FLAG_LIGHT_BC4 = 2097152;
static const uint FLAG_LIGHT_SIGNED = 4194304;
// The light map has the channels of WWMI's packed mask, not one or two.
static const uint FLAG_PACKED_MASK = 8388608;
static const uint FLAG_OUTLINE_MASK = 16777216;
// A character motion poses the mesh with skinBlend and skinBones.
static const uint FLAG_SKINNED = 33554432;
// The mesh multiplies what lies behind it by the tint, with the multiply blend state.
static const uint FLAG_MULTIPLY = 67108864;
// The mesh is drawn at the tint's alpha.
static const uint FLAG_TRANSLUCENT = 134217728;
static const uint FLAG_EFMI_SDF = 1u << 28;
static const uint FLAG_EFMI_OVERLAY = 1u << 29;
static const uint FLAG_EFMI_SKIN = 1u << 30;
static const uint FLAG_EFMI_STOCK_CUTOUT = 1u << 31;

// The body shape editor's brush cursor: a circle around centre spanned by u and v, in model space.
cbuffer Ring : register(b2) {
    float4 ringCenter;
    float4 ringU;
    float4 ringV;
    float4 ringColor; // premultiplied, display-referred
};

static const uint RING_SEGMENTS = 64;

static const uint TOON_GIMI = 1;
static const uint TOON_SRMI = 2;
static const uint TOON_ZZMI = 3;
static const uint TOON_WWMI = 4;
static const uint TOON_EFMI = 5;
static const uint ZZMI_FACE_SURFACE = 16;
static const uint ZZMI_FLAT = 32;
static const uint ZZMI_MOUTH_INTERIOR = 64;

uint toonMode() { return (uint)(toonLight.w + 0.5); }

// The shading values of each profile, at the slots viewerToonParams gives them; a profile reads only its own.
#define GIMI_LIGHT_AREA toonParams[0].x
#define GIMI_SHADOW_BRIGHTNESS toonParams[0].y
#define GIMI_BRIGHTNESS toonParams[0].z
#define GIMI_SPECULAR toonParams[0].w
#define GIMI_RIM_STRENGTH toonParams[1].x
#define GIMI_EMISSION toonParams[1].y
#define GIMI_OUTLINE_WIDTH toonParams[1].z
#define GIMI_COLOR_CORRECTION toonParams[1].w
#define GIMI_OUTLINE_COLOR toonParams[2].xyz
#define SRMI_LIGHT_AREA toonParams[0].x
#define SRMI_SPECULAR toonParams[0].y
#define SRMI_RIM_STRENGTH toonParams[0].z
#define SRMI_OUTLINE_WIDTH toonParams[0].w
#define SRMI_SHADOW_TINT toonParams[1].xyz
#define SRMI_OUTLINE_COLOR toonParams[2].xyz
#define ZZMI_SHADOW_BRIGHTNESS toonParams[0].x
#define ZZMI_SHALLOW_BRIGHTNESS toonParams[0].y
#define ZZMI_SPECULAR_INTENSITY toonParams[0].z
#define ZZMI_RIM_STRENGTH toonParams[0].w
#define ZZMI_EMISSION toonParams[1].x
#define ZZMI_OUTLINE_WIDTH toonParams[1].y
#define ZZMI_OUTLINE_BRIGHTNESS toonParams[1].z
#define WWMI_SHADOW_PROCESS toonParams[0].x
#define WWMI_SHADOW_WIDTH toonParams[0].y
#define WWMI_SHADOW_BRIGHTNESS toonParams[0].z
#define WWMI_SPECULAR toonParams[0].w
#define WWMI_RIM_STRENGTH toonParams[1].x
#define WWMI_OUTLINE_WIDTH toonParams[1].y
#define WWMI_OUTLINE_COLOR toonParams[2].xyz
#define EFMI_BRIGHTNESS toonParams[0].x
#define EFMI_SHADOW_BRIGHTNESS toonParams[0].y
#define EFMI_SOFTNESS toonParams[0].z
// The menu's light area grows the shadow, as the other profiles' does, so it is the negated bias of N.L.
#define EFMI_RANGE_BIAS (-toonParams[0].w)
#define EFMI_SPECULAR toonParams[1].x
#define EFMI_RIM_STRENGTH toonParams[1].y
#define EFMI_OUTLINE_WIDTH toonParams[1].z
#define EFMI_OUTLINE_BRIGHTNESS toonParams[1].w

static const uint TONE_NEUTRAL = 0;
static const uint TONE_ACES = 1;

Texture2D diffuseMap : register(t0);
Texture2D normalMap : register(t1);
Texture2D cutoutMap : register(t2);
Texture2D<float2> dfgLUT : register(t3);
Texture2D lightMap : register(t4);
// Ramps and the metal map run from the top as images do, so they are read at 1 - v of the React viewer's
// bottom-up coordinates.
Texture2D rampMap : register(t5);
Texture2D metalMap : register(t6);
Texture2D faceLightMap : register(t7);
Texture2D faceShadowMap : register(t8);
Texture2D<float> shadowMap : register(t9);
// The material map, the normal map read as shading data and EFMI's face highlight; the shaders that read them
// check their flags, as the zero views of missing maps sample black.
Texture2D materialMap : register(t10);
Texture2D dataMap : register(t11);
Texture2D highlightMap : register(t12);
// EFMI's outline width mask, read by the outline hull's vertex shader.
Texture2D outlineWidthMap : register(t13);
// A posed mesh's bone weights by vertex, x and y holding four 16-bit skeleton nodes (0xffff for none) and z and w
// their four 16-bit unorm weights, and the skeleton's 3x4 matrices from the rest pose to the motion's frame. An
// all-zero matrix marks a node the motion puts out of sight: skin drops a vertex that such nodes carry more than half
// of, and skins the others by their remaining nodes.
struct SkinBone {
    float4 r0;
    float4 r1;
    float4 r2;
};
StructuredBuffer<uint4> skinBlend : register(t14);
StructuredBuffer<SkinBone> skinBones : register(t15);
Texture2D<float4> efmiSDFMap : register(t16);
Texture2D<float> efmiSceneDepth : register(t17);

SamplerState linearWrap : register(s0);
SamplerState linearClamp : register(s1);
SamplerComparisonState shadowCompare : register(s2);

struct VSIn {
    float3 pos : POSITION;
    float3 normal : NORMAL;
    float3 nextPos : POSITION1; // the geometry of the animation's next frame
    float3 nextNormal : NORMAL1;
    float4 nextTangent : TANGENT1;
    float3 nextOutline : TEXCOORD3;
    float2 uv : TEXCOORD0;
    float2 uv1 : TEXCOORD2; // the second UV set, or the first where the mesh has none
    float4 tangent : TANGENT;
    float3 outline : TEXCOORD1; // direction of the outline hull
    float4 color : COLOR;
};

struct VSOut {
    float4 pos : SV_Position;
    float3 worldPos : POSITION1;
    float3 normal : NORMAL;
    float2 uv : TEXCOORD0;
    float2 uv1 : TEXCOORD2;
    float4 tangent : TANGENT;
    float3 bitangent : BINORMAL;
    float4 color : COLOR;
    float4 shadowCoord : TEXCOORD1;
    float zzmiMouthInterior : TEXCOORD3;
};

// The mesh builder flips V for WebGL's bottom-up rows; Direct3D rows run top-down.
float2 textureUV(float2 uv) { return float2(uv.x, 1 - uv.y); }

// morph moves the vertex morphWeight of the way to the next frame's geometry, before a motion skins it.
VSIn morph(VSIn i, float weight, uint directionMode) {
    if (weight <= 0) return i;
    i.pos = lerp(i.pos, i.nextPos, weight);
    float3 normal = lerp(i.normal, i.nextNormal, weight);
    if (directionMode != 0) {
        if (weight >= 1) {
            i.normal = i.nextNormal;
            i.tangent = i.nextTangent;
            i.outline = i.nextOutline;
            return i;
        }
        float3 tangent = lerp(i.tangent.xyz, i.nextTangent.xyz, weight);
        float3 outline = lerp(i.outline, i.nextOutline, weight);
        if (directionMode == 1) {
            normal = dot(normal, normal) > 1e-24 ? normalize(normal) : i.normal;
            tangent = dot(tangent, tangent) > 1e-24 ? normalize(tangent) : i.tangent.xyz;
            outline = dot(outline, outline) > 1e-24 ? normalize(outline) : i.outline;
        }
        i.normal = normal;
        i.tangent = float4(tangent, weight < 0.5 ? i.tangent.w : i.nextTangent.w);
        i.outline = outline;
    } else {
        i.normal = dot(normal, normal) > 0 ? normalize(normal) : i.normal;
    }
    return i;
}

// skin poses vertex id of a skinned mesh with linear blend skinning, its weights normalized to their sum, as the
// game skins the mod's buffers; the tangent and outline direction turn with it.
VSIn skin(VSIn i, uint id, uint meshFlags) {
    if ((meshFlags & FLAG_SKINNED) == 0) return i;
    uint4 blend = skinBlend[id];
    uint nodes[4] = { blend.x & 0xffff, blend.x >> 16, blend.y & 0xffff, blend.y >> 16 };
    float weights[4] = {
        (blend.z & 0xffff) / 65535.0, (blend.z >> 16) / 65535.0, (blend.w & 0xffff) / 65535.0, (blend.w >> 16) / 65535.0
    };
    float3x4 identity = float3x4(1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0);
    float3x4 m = 0;
    float total = 0;
    float hiddenWeight = 0;
    float unmappedWeight = 0;
    [unroll] for (uint k = 0; k < 4; k++) {
        if (weights[k] == 0) continue;
        if (nodes[k] == 0xffff) {
            unmappedWeight += weights[k];
            continue;
        }
        SkinBone b = skinBones[nodes[k]];
        if (!any(b.r0) && !any(b.r1) && !any(b.r2)) {
            hiddenWeight += weights[k];
            continue;
        }
        m += weights[k] * float3x4(b.r0, b.r1, b.r2);
        total += weights[k];
    }
    // The rasterizer discards a primitive with a NaN vertex position.
    if (hiddenWeight > total + unmappedWeight) {
        i.pos = asfloat(0x7fc00000).xxx;
        return i;
    }
    m = total > 0 ? m / total : identity;
    float3x3 rotation = (float3x3)m;
    i.pos = mul(m, float4(i.pos, 1));
    float3 normal = mul(rotation, i.normal);
    i.normal = dot(normal, normal) > 0 ? normalize(normal) : 0;
    i.tangent.xyz = mul(rotation, i.tangent.xyz);
    i.outline = mul(rotation, i.outline);
    return i;
}

VSIn posedVertex(VSIn i, uint id) {
    i = skin(morph(i, morphWeight, recordMorph), id, flags);
    i.pos.y += offsetY;
    return i;
}

VSOut vs_main(VSIn i, uint id : SV_VertexID) {
    i = posedVertex(i, id);
    VSOut o;
    float4 worldPos = mul(world, float4(i.pos, 1));
    o.pos = mul(viewProj, worldPos);
    o.worldPos = worldPos.xyz;
    o.normal = mul((float3x3)world, i.normal);
    o.uv = textureUV(i.uv);
    o.uv1 = textureUV(i.uv1);
    float3 tangent = mul((float3x3)world, i.tangent.xyz);
    o.tangent = float4(tangent, i.tangent.w);
    o.bitangent = cross(o.normal, tangent) * i.tangent.w;
    o.color = i.color;
    uint faceFlags = (uint)(i.color.b * 255 + 0.5);
    bool mouthInterior = (faceFlags & (ZZMI_FACE_SURFACE | ZZMI_MOUTH_INTERIOR)) == ZZMI_MOUTH_INTERIOR;
    o.zzmiMouthInterior = mouthInterior && (flags & (FLAG_FACE | FLAG_VERTEX_COLOR)) == (FLAG_FACE | FLAG_VERTEX_COLOR) ? 1 : 0;
    float3 normal = dot(o.normal, o.normal) > 0 ? normalize(o.normal) : 0;
    o.shadowCoord = mul(shadowViewProj, float4(worldPos.xyz + normal * toonShadow.z, 1));
    return o;
}

struct DepthOut {
    float4 pos : SV_Position;
    float2 uv : TEXCOORD0;
    float2 uv1 : TEXCOORD2;
};

DepthOut depthVertex(VSIn i, uint id, float4x4 projection) {
    i = posedVertex(i, id);
    DepthOut o;
    o.pos = mul(projection, mul(world, float4(i.pos, 1)));
    o.uv = textureUV(i.uv);
    o.uv1 = textureUV(i.uv1);
    return o;
}

DepthOut vs_shadow(VSIn i, uint id : SV_VertexID) {
    return depthVertex(i, id, shadowViewProj);
}

DepthOut vs_efmi_depth(VSIn i, uint id : SV_VertexID) {
    return depthVertex(i, id, viewProj);
}

bool cutout(float2 uv, float2 uv1) {
    if ((flags & FLAG_CUTOUT) == 0) return false;
    if ((flags & FLAG_EFMI_STOCK_CUTOUT) == 0) return cutoutMap.Sample(linearWrap, uv).r < 0.5;
    float2 sourceUV = textureUV(efmiCutout.w != 0 ? uv1 : uv);
    float2 tile = (efmiCutout.yz * 512 + lerp(0.5, 511.5, frac(sourceUV))) / float2(4096, 3072);
    return cutoutMap.SampleLevel(linearClamp, tile, 0).r < efmiCutout.x;
}

void ps_efmi_depth(DepthOut i) {
    if (cutout(i.uv, i.uv1)) discard;
}

float3 srgbToLinear(float3 c) {
    return c <= 0.04045 ? c / 12.92 : pow((c + 0.055) / 1.055, 2.4);
}

float3 linearToSrgb(float3 c) {
    c = saturate(c);
    return c <= 0.0031308 ? c * 12.92 : 1.055 * pow(c, 1 / 2.4) - 0.055;
}

struct Particle {
    float4 offsetAngle;
    float4 sizeBillboard;
    float4 color;
    float4 uv;
};

cbuffer Effects : register(b4) {
    float4 effectTint;
    float2 effectScroll;
    uint effectAlpha;
    float additive;
    uint maskChannel;
    float smoke;
    float effectBaseColor;
    float fullHeight;
    Particle particles[128];
};

struct EffectOut {
    float4 pos : SV_Position;
    float2 uv : TEXCOORD0;
    float4 sprite : TEXCOORD1;
    float4 color : COLOR;
};

EffectOut vs_effect(VSIn i, uint id : SV_VertexID, uint instance : SV_InstanceID) {
    Particle p = particles[instance];
    float3 local = i.pos * p.sizeBillboard.xyz;
    float s, c;
    sincos(p.offsetAngle.w, s, c);
    float2x2 rotation = float2x2(c, -s, s, c);
    EffectOut o;
    float coverage = 1;
    if (p.sizeBillboard.w > 0) {
        // The sprite faces the camera but its centre and scale follow the emitter's animated bone.
        SkinBone b = skinBones[skinBlend[id].x & 0xffff];
        float3x4 emitter = float3x4(b.r0, b.r1, b.r2);
        float3 centre = mul(emitter, float4(p.offsetAngle.xyz, 1));
        float4 eyePos = mul(view, mul(world, float4(centre, 1)));
        float3x3 axes = transpose(mul((float3x3)world, (float3x3)emitter));
        float2 scale = float2(length(axes[0]), length(axes[1]));
        // A stretched sprite can be several pixels long but too narrow to sample between pixel centres.
        float2 pixels = abs(p.sizeBillboard.xy * scale * proj._22) * viewport.w / max(0.0001, -2 * eyePos.z);
        float2 extent = saturate(pixels / 2);
        coverage = sqrt(extent.x * extent.y);
        eyePos.xy += mul(rotation, local.xy / max(extent, 0.001)) * scale;
        o.pos = mul(proj, eyePos);
    } else {
        local.xy = mul(rotation, local.xy);
        i.pos = local + p.offsetAngle.xyz;
        i = skin(i, id, FLAG_SKINNED);
        o.pos = mul(viewProj, mul(world, float4(i.pos, 1)));
    }
    o.sprite = float4(textureUV(i.uv), p.sizeBillboard.w, coverage);
    o.uv = o.sprite.xy * p.uv.xy + p.uv.zw + effectScroll;
    o.color = p.color * effectTint;
    return o;
}

struct EffectTargets {
    float4 color : SV_Target0;
    float4 emission : SV_Target1;
};

EffectTargets ps_effect(EffectOut i) {
    float4 texel = diffuseMap.Sample(linearWrap, i.uv);
    float mask = effectAlpha == 0 ? texel.r : effectAlpha == 1 ? texel.g : effectAlpha == 2 ? texel.b : 1;
    if (maskChannel != 0) {
        float4 shape = cutoutMap.Sample(linearClamp, i.sprite.xy);
        mask *= shape[min(maskChannel - 1, 3)];
    }
    if (i.sprite.z > 0) {
        float2 edge = min(i.sprite.xy, 1 - i.sprite.xy);
        mask *= smoothstep(0, 0.1, min(edge.x, edge.y));
    }
    float alpha = saturate(mask * texel.a * i.color.a);
    float3 tint = max(0, i.color.rgb);
    if (smoke != 0) tint *= lerp(0.25, 1, texel.r);

    float3 light = tint * mask;
    if (effectBaseColor != 0 && i.sprite.z == 0 && smoke == 0) {
        float3 base = srgbToLinear(texel.rgb);
        if (maskChannel != 0) {
            light *= base.r;
            alpha *= base.r * base.r;
        } else {
            // Reserve the emissive response for highlights so the diffuse pattern stays visible.
            light = tint * (base * 0.21 + pow(base, 25) * 4);
        }
    } else if (i.sprite.z > 0) {
        // Crops of one wallpaper must classify the same sprite identically.
        float2 size = 1 / max(fullHeight * fwidth(i.sprite.xy), 0.00001);
        float spark = 1 - smoothstep(0.008, 0.045, max(size.x, size.y));
        float2 radial = 2 * i.sprite.xy - 1;
        light *= lerp(0.045, 12, spark);
        alpha *= lerp(mask * mask, saturate(1.2 - dot(radial, radial)), spark) * i.sprite.w;
    } else {
        light *= 2 / (1 + 6 * max(0, i.color.a));
        alpha *= sqrt(mask);
        if (maskChannel != 0) {
            float edge = min(i.sprite.y, 1 - i.sprite.y);
            alpha *= smoothstep(0, 0.18, edge);
        }
    }

    // Blend in display space, but keep the unclipped hue and intensity for the bloom pass.
    light *= alpha;
    float peak = max(light.r, max(light.g, light.b));
    float opacity = additive != 0 ? 0 : alpha;
    EffectTargets o;
    o.color = float4(linearToSrgb(light) * pow(alpha, 0.42), opacity);
    float3 emission = light * smoothstep(0.65, 1.6, peak) / max(1, peak / 16);
    o.emission = float4(emission * light / max(0.001, peak), opacity);
    return o;
}

Texture2DMS<float4> bloomSamples : register(t25);

float4 ps_bloom_msaa(float4 pos : SV_Position) : SV_Target {
    uint width, height, samples;
    bloomSamples.GetDimensions(width, height, samples);
    float3 sum = 0;
    [unroll] for (uint k = 0; k < 4; k++) {
        uint2 pixel = min(2 * uint2(pos.xy) + uint2(k & 1, k >> 1), uint2(width, height) - 1);
        for (uint s = 0; s < samples; s++) sum += bloomSamples.Load(pixel, s).rgb;
    }
    return float4(sum / (4 * samples), 0);
}

float3 bloomFilter(float2 uv, float2 pixel) {
    float2 d = pixel * 0.75;
    return 0.25 * (diffuseMap.SampleLevel(linearClamp, uv + d, 0).rgb +
                   diffuseMap.SampleLevel(linearClamp, uv - d, 0).rgb +
                   diffuseMap.SampleLevel(linearClamp, uv + float2(d.x, -d.y), 0).rgb +
                   diffuseMap.SampleLevel(linearClamp, uv + float2(-d.x, d.y), 0).rgb);
}

float4 ps_bloom_filter(float4 pos : SV_Position, float2 uv : TEXCOORD0) : SV_Target {
    uint width, height;
    diffuseMap.GetDimensions(width, height);
    return float4(bloomFilter(uv, 1.0 / float2(width, height)), 0);
}

float4 ps_bloom(float4 pos : SV_Position) : SV_Target {
    uint width, height;
    diffuseMap.GetDimensions(width, height);
    float2 pixel = 1.0 / float2(width, height);
    float3 glow = bloomFilter(pos.xy * 0.5 * pixel, pixel * 0.6);
    return float4(linearToSrgb(glow * 0.06), 0);
}

// Perturbs n by a tangent-space normal using a frame derived from screen-space derivatives, as three.js
// perturbNormal2Arb does; vertex tangents of game meshes often hold outline normals instead. face flips the
// frame of back faces back, as three.js does for double-sided materials.
float3 perturbNormal(float3 n, float face, float3 worldPos, float2 uv, float3 mapN) {
    // ddy runs down the screen; the frame below expects it to run up, as in GLSL.
    float3 q0 = ddx(worldPos);
    float3 q1 = -ddy(worldPos);
    float2 st0 = ddx(uv);
    float2 st1 = -ddy(uv);
    float3 q1perp = cross(q1, n);
    float3 q0perp = cross(n, q0);
    float3 t = q1perp * st0.x + q0perp * st1.x;
    float3 b = q1perp * st0.y + q0perp * st1.y;
    float det = max(dot(t, t), dot(b, b));
    // Reflection reverses ddx and thus both derivative-based tangent vectors.
    float scale = det == 0 ? 0 : rsqrt(det) * face * sign(proj[0][0]);
    return normalize(t * (mapN.x * scale) + b * (mapN.y * scale) + n * mapN.z);
}

// Perturbs n with the vertex tangent frame, as three.js does whenever the geometry has tangents.
float3 perturbNormalTangent(float3 n, float face, VSOut i, float3 mapN) {
    float3 t = normalize(i.tangent.xyz) * face;
    float3 b = normalize(i.bitangent) * face;
    return normalize(t * mapN.x + b * mapN.y + n * mapN.z);
}

float3 sampleNormal(float2 uv) {
    float3 texel = normalMap.Sample(linearWrap, uv).xyz;
    float3 n = texel * 2 - 1;
    if (normalMode == 2) n = texel;
    if (normalMode == 3) n.xy = n.xx;
    if (normalMode == 4) n.xy = texel.xx;
    if (normalMode > 0) n.z = sqrt(max(0, 1 - dot(n.xy, n.xy)));
    n.y = -n.y;
    return n;
}

// environmentRadiance is the PMREM environment towards d at a roughness, from its SH: three.js maps the
// roughness to a mip of the cube-UV atlas, and mip m holds PMREM level 8 - m.
float environmentRadiance(float3 d, float roughness) {
    float mip;
    if (roughness >= 0.8) mip = (1.0 - roughness) * 1.0 / 0.2 - 2.0;
    else if (roughness >= 0.4) mip = (0.8 - roughness) * 3.0 / 0.4 - 1.0;
    else if (roughness >= 0.305) mip = (0.4 - roughness) * 1.0 / 0.095 + 2.0;
    else if (roughness >= 0.21) mip = (0.305 - roughness) * 1.0 / 0.095 + 3.0;
    else mip = -2.0 * log2(1.16 * roughness);
    float level = clamp(8.0 - mip, 0.0, 10.0);
    uint lower = (uint)floor(level);
    float3 bands = lerp(envLevels[lower].xyz, envLevels[min(lower + 1, 10)].xyz, level - lower);

    float x = d.x, y = d.y, z = d.z;
    float radiance = envSH[0].x * 0.282095 * bands.x;
    radiance += (envSH[1].x * y + envSH[2].x * z + envSH[3].x * x) * 0.488603 * bands.y;
    radiance += (envSH[4].x * 1.092548 * x * y + envSH[5].x * 1.092548 * y * z +
                 envSH[6].x * 0.315392 * (3 * z * z - 1) + envSH[7].x * 1.092548 * x * z +
                 envSH[8].x * 0.546274 * (x * x - y * y)) * bands.z;
    return max(radiance, 0) * shading.y;
}

float3 fresnelSchlick(float3 f0, float dotVH) {
    float fresnel = exp2((-5.55473 * dotVH - 6.98316) * dotVH);
    return f0 * (1 - fresnel) + fresnel;
}

float3 brdfGGX(float3 l, float3 v, float3 n, float3 f0, float roughness) {
    float alpha = roughness * roughness;
    float a2 = alpha * alpha;
    float3 h = normalize(l + v);
    float dotNL = saturate(dot(n, l));
    float dotNV = saturate(dot(n, v));
    float dotNH = saturate(dot(n, h));
    float dotVH = saturate(dot(v, h));
    float gv = dotNL * sqrt(a2 + (1 - a2) * dotNV * dotNV);
    float gl = dotNV * sqrt(a2 + (1 - a2) * dotNL * dotNL);
    float visibility = 0.5 / max(gv + gl, 1e-6);
    float denom = dotNH * dotNH * (a2 - 1) + 1;
    float distribution = a2 / (PI * denom * denom);
    return fresnelSchlick(f0, dotVH) * visibility * distribution;
}

void multiscattering(float2 dfg, float3 f0, out float3 single, out float3 multi) {
    float3 fssEss = f0 * dfg.x + dfg.y;
    float ems = 1 - (dfg.x + dfg.y);
    float3 favg = f0 + (1 - f0) * 0.047619;
    single = fssEss;
    multi = fssEss * favg / (1 - ems * favg) * ems;
}

float3 directLight(float4 light, float3 n, float3 v, float3 diffuse, float3 f0, float3 compensation,
                   float roughness) {
    float3 l = light.xyz;
    float3 irradiance = saturate(dot(n, l)) * light.w;
    float3 specular = irradiance * brdfGGX(l, v, n, f0, roughness) * compensation;
    float dotVH = saturate(dot(v, normalize(l + v)));
    return specular + irradiance * diffuse / PI * (1 - fresnelSchlick(0.04, dotVH));
}

float3 neutralToneMapping(float3 color) {
    const float startCompression = 0.8 - 0.04;
    const float desaturation = 0.15;
    float x = min(color.r, min(color.g, color.b));
    float offset = x < 0.08 ? x - 6.25 * x * x : 0.04;
    color -= offset;
    float peak = max(color.r, max(color.g, color.b));
    if (peak < startCompression) return color;
    float d = 1 - startCompression;
    float newPeak = 1 - d * d / (peak + d - startCompression);
    color *= newPeak / peak;
    float g = 1 - 1 / (desaturation * (peak - newPeak) + 1);
    return lerp(color, newPeak, g);
}

float3 acesFilmicToneMapping(float3 color) {
    color /= 0.6;
    color = float3(0.59719, 0.07600, 0.02840) * color.r + float3(0.35458, 0.90834, 0.13383) * color.g +
            float3(0.04823, 0.01566, 0.83777) * color.b;
    float3 a = color * (color + 0.0245786) - 0.000090537;
    float3 b = color * (0.983729 * color + 0.4329510) + 0.238081;
    color = a / b;
    color = float3(1.60475, -0.10208, -0.00327) * color.r + float3(-0.53108, 1.10813, -0.07276) * color.g +
            float3(-0.07367, -0.00605, 1.07602) * color.b;
    return saturate(color);
}

// A step whose edge spans one screen pixel, so toon boundaries do not alias.
float toonStep(float edge, float x, float softness = 0) {
    float distance = x - edge;
    float width = max(fwidth(distance), max(softness, 1e-4));
    return smoothstep(-width, width, distance);
}

// The game's rims compare scene depth a few pixels outward along the normal. Without a depth texture this is
// 1 within a band of that many pixels inside the silhouette, measured as N.V over its screen derivative. N.V uses
// the interpolated geometry normal, from either side: a normal map's detail would inflate the derivative and fill
// the whole surface.
float toonSilhouetteBand(VSOut i, float3 v, float pixels) {
    float NoV = abs(dot(normalize(i.normal), v));
    float distance = NoV / max(fwidth(NoV), 1e-4);
    return 1 - smoothstep(pixels - 1, pixels, distance);
}

// The SDF encodes azimuth. Project before normalizing so light elevation and the slope of the
// mesh's mean normal do not shift the shadow across the eyes.
float2 toonFaceLight() {
    float2 forward = mul((float3x3)world, faceForward.xyz).xz;
    forward = dot(forward, forward) > 1e-8 ? normalize(forward) : float2(0, 1);
    float2 light = toonLight.xz;
    light = dot(light, light) > 1e-8 ? normalize(light) : forward;
    return float2(dot(forward, light), forward.y * light.x - forward.x * light.y);
}

// three.js's PCF shadow: five comparisons on a Vogel disk of one texel, turned by interleaved gradient noise.
float shadowOcclusion(float4 coord, float2 pixel) {
    coord.xyz /= coord.w;
    float2 uv = float2(coord.x * 0.5 + 0.5, 0.5 - coord.y * 0.5);
    float depth = coord.z + toonShadow.y;
    if (any(uv < 0) || any(uv > 1) || depth > 1) return 1;
    float radius = 1 / toonShadow.w;
    float phi = frac(52.9829189 * frac(dot(pixel, float2(0.06711056, 0.00583715)))) * 2 * PI;
    float shadow = 0;
    [unroll] for (int k = 0; k < 5; k++) {
        float r = sqrt((k + 0.5) / 5);
        float theta = k * 2.399963229728653 + phi;
        shadow += shadowMap.SampleCmpLevelZero(shadowCompare, uv + float2(cos(theta), sin(theta)) * r * radius, depth);
    }
    return shadow * 0.2;
}

void efmiShadowKernel(float offset, out float3 weight, out float3 tap) {
    float edge = 0.5 * (offset + 0.5) * (offset + 0.5);
    float left = min(offset, 0);
    float right = max(offset, 0);
    float3 a = float3(edge - offset, 1 - offset, 2 - offset - left * left);
    float3 b = float3(2 + offset - right * right, 1 + offset, edge);
    weight = float3(a.x + a.y, a.z + b.x, b.y + b.z);
    tap = float3(a.y, b.x, b.z) / weight + float3(-2.5, -0.5, 1.5);
    weight *= 0.16;
}

float efmiShadow(float3 position, float3 normal) {
    if (toonShadow.x < 0.5) return 1;
    float bias = 1 - clamp(-dot(normal, toonLight.xyz), 0, 0.9);
    position += (toonLight.xyz * toonShadow.y + normal * toonShadow.z) * bias;
    float4 clip = mul(shadowViewProj, float4(position, 1));
    float2 uv = clip.xy / clip.w * float2(0.5, -0.5) + 0.5;
    float z = clip.z / clip.w;
    if (any(uv <= 0) || any(uv >= 1) || z >= 1) return 1;

    float2 texel = uv * toonShadow.w;
    float2 center = floor(texel + 0.5);
    float3 wx, wy, ux, uy;
    efmiShadowKernel(texel.x - center.x, wx, ux);
    efmiShadowKernel(texel.y - center.y, wy, uy);
    float visibility = 0;
    [unroll] for (uint y = 0; y < 3; y++) {
        [unroll] for (uint x = 0; x < 3; x++) {
            float2 sampleUV = (center + float2(ux[x], uy[y])) / toonShadow.w;
            visibility += wx[x] * wy[y] * shadowMap.SampleCmpLevelZero(shadowCompare, sampleUV, max(z, 0));
        }
    }
    return saturate(visibility);
}

// The same material switches select the ramp, specular parameters and outline.
uint gimiMaterialIndex(float alpha) {
    float4 enabled = (characterUse & CHARACTER_VALUES) != 0 ? character[12] : 1;
    if (alpha >= 0.8) return enabled.x > 0.5 ? 1 : 0;
    if (alpha >= 0.6) return enabled.w > 0.5 ? 4 : 0;
    if (alpha >= 0.4) return enabled.y > 0.5 ? 2 : 0;
    return alpha >= 0.2 && enabled.z > 0.5 ? 3 : 0;
}

float3 genshinToneMap(float3 color) {
    float3 balanced = color * float3(1.025, 1, 0.91);
    float luminance = dot(balanced, float3(0.2126, 0.7152, 0.0722));
    float saturation = 0.95 - 0.14 * smoothstep(0.09, 0.45, luminance);
    balanced = lerp(luminance, balanced, saturation);

    // Roll off only the brightest highlights so the ramp's midtones keep their contrast.
    float3 excess = max(balanced - 0.85, 0);
    balanced -= excess * excess / (0.15 + excess);
    return lerp(color, balanced, saturate(GIMI_COLOR_CORRECTION));
}

// GI Surface and Diffuse in HJT use vertex red for AO and green for the width of the shadow ramp.
float3 gimiToon(VSOut i, float3 n, float3 v, float3 albedo, float emissionMask) {
    float3 l = toonLight.xyz;
    float4 lightTexel = lightMap.Sample(linearWrap, i.uv);
    float4 vertexColor = (flags & FLAG_VERTEX_COLOR) != 0 ? i.color : float4(1, 0.5, 1, 0.5);
    float face = (flags & FLAG_FACE) != 0 ? 1 : 0;
    bool values = (characterUse & CHARACTER_VALUES) != 0;
    float lightArea = (characterUse & CHARACTER_LIGHT_AREA) != 0 ? character[11].y : GIMI_LIGHT_AREA;
    float NoL = dot(n, l);
    uint id = gimiMaterialIndex(lightTexel.a);
    float row = 4 - id;

    // The light map's AO is pushed away from 0.5 and scaled by the vertex AO; near 0 or 1 it forces shadow or
    // light.
    float aoOffset = lightTexel.g - 0.5;
    float threshold = (2 * aoOffset * abs(aoOffset) + 0.5) * vertexColor.r;
    float area = threshold > 0.95 ? 1 : (threshold < 0.05 ? 0 : (NoL * 0.4975 + 0.5 + threshold) * 0.5);
    float lit = toonStep(lightArea, area);
    float rampWidth = max(0.01, 2 * vertexColor.g);
    float rampU = saturate(1 - (lightArea - area) / (max(lightArea, 0.001) * rampWidth));

    if (face > 0.5) {
        row = faceForward.w;
        float2 faceLight = toonFaceLight();
        if (toonState.z > 0.5) {
            float2 faceUV = i.uv;
            if (faceLight.y >= 0) faceUV.x = 1 - faceUV.x;
            float angle = atan2(abs(faceLight.y), faceLight.x) / PI;
            float faceThreshold = clamp(smoothstep(0, 1, angle), 0.001, 0.999);
            lit = toonStep(faceThreshold, faceLightMap.SampleLevel(linearClamp, faceUV, 0).a, 0.001);
            lit = lerp(lit, 1, faceShadowMap.SampleLevel(linearClamp, i.uv, 0).a * toonState.w);
        } else {
            lit = smoothstep(-0.35, -0.15, faceLight.x);
        }
        rampU = 0;
    }

    // The cast shadow darkens like the ramp's deepest column.
    float occlusion = toonShadow.x > 0.5 ? shadowOcclusion(i.shadowCoord, i.pos.xy) : 1;
    float rampV = (row + 5 * toonState.y + 0.5) / 10;
    float3 ramp = rampMap.SampleLevel(linearClamp, float2(rampU, 1 - rampV), 0).rgb;
    float3 shade = ramp * lerp(GIMI_SHADOW_BRIGHTNESS, 1, smoothstep(0.9, 1, rampU));
    shade = lerp(shade, 1, lit);
    if (toonShadow.x > 0.5) {
        float3 cast = rampMap.SampleLevel(linearClamp, float2(0, 1 - rampV), 0).rgb;
        shade = lerp(cast * GIMI_SHADOW_BRIGHTNESS, shade, occlusion);
    }
    lit *= occlusion;

    // Light map red at 0.9 and above marks metal, drawn from a view-space matcap with a sharp highlight, both
    // dimmed in shadow, with HoyoToon's default metal values or the character's.
    float4 metalDark = float4(0.51, 0.3, 0.19, 3);
    float4 metalLight = float4(1, 1, 1, 90);
    float4 metalShadow = float4(0.78, 0.77, 0.82, 15);
    float4 metalSpecularColor = float4(1, 1, 1, 0.2);
    float metalEnabled = 1;
    if (values) {
        metalDark = character[13];
        metalLight = character[14];
        metalShadow = character[15];
        metalSpecularColor = character[16];
        metalEnabled = character[11].z;
    }
    float3 halfDirection = l + v;
    halfDirection *= rsqrt(max(dot(halfDirection, halfDirection), 1e-6));
    float NoH = max(dot(n, halfDirection), 0.001);
    float metal = step(0.9, lightTexel.r) * step(0.5, metalEnabled);
    float2 matcap = normalize(mul((float3x3)view, n)).xy * 0.5 + 0.5;
    float metalTexel = metalMap.SampleLevel(linearClamp, float2(matcap.x, 1 - matcap.y), 0).r;
    metalTexel = saturate(metalTexel * metalDark.w);
    float3 metalSpecular = saturate(pow(NoH, metalLight.w) * metalShadow.w) * lightTexel.b *
                           lerp(metalSpecularColor.w, 1, lit) * metalSpecularColor.rgb;
    float3 metalColor = albedo * lerp(metalDark.rgb, metalLight.rgb, metalTexel) * lerp(metalShadow.rgb, 1, lit);

    // Light map B cuts out a constant-strength highlight. The lobe controls its shape only.
    float3 specularColor = GIMI_SPECULAR;
    float shininess = 10;
    if (values) {
        specularColor = character[id].rgb * character[5 + id].w * characterScale;
        shininess = character[id].w;
    }
    float term = pow(NoH, shininess);
    float3 specular = toonStep(1 - lightTexel.b, term) * lightTexel.r * specularColor * occlusion;
    // The metal material has its own shadow tint and specular attenuation.
    float3 surface = albedo * shade + specular * (1 - face);
    float3 toon = lerp(surface, metalColor + metalSpecular, metal * (1 - face)) * GIMI_BRIGHTNESS;

    // Soften the directional bias when the light aligns with the view.
    float3 rimDirection = l - v;
    float rimFacing = dot(n, rimDirection) * rsqrt(max(dot(rimDirection, rimDirection), 0.01));
    float rimLight = smoothstep(-0.2, 0.6, rimFacing);
    float viewDepth = abs(mul(view, float4(i.worldPos, 1)).z) * toonState.x;
    float rimWidth = clamp(viewport.w / 540, 1.25, 3);
    float rimBand = toonSilhouetteBand(i, v, rimWidth) * saturate(1 - viewDepth / 5);
    toon += saturate(albedo * 5) * rimLight * rimBand * GIMI_RIM_STRENGTH * (1 - face);

    if ((flags & FLAG_EMISSION) != 0) toon += albedo * emissionMask * GIMI_EMISSION;
    return toon;
}

// srmiMaterialIndex is the character's slot for a Star Rail material ID; HoyoToon reads hair's values from
// material 0 whatever its light map holds.
uint srmiMaterialIndex(float alpha) {
    return (flags & FLAG_HAIR) != 0 ? 0 : (uint)min(floor(8 * alpha), 7);
}

// srmiToon is HoyoToon's Star Rail shading with the character's warm ramp, which mods do not ship, or one shadow
// tint for every material without it. The light map holds the rim mask in R, AO in G, the specular threshold in B and the
// material in A; the face reads its SDF from the alpha of its own light map, the game's FaceMap.
float3 srmiToon(VSOut i, float3 n, float3 v, float3 albedo) {
    float3 l = toonLight.xyz;
    float4 lightTexel = lightMap.Sample(linearWrap, i.uv);
    float4 vertexColor = (flags & FLAG_VERTEX_COLOR) != 0 ? i.color : float4(1, 0.5, 0, 0.5);
    float face = (flags & FLAG_FACE) != 0 ? 1 : 0;
    float occlusion = toonShadow.x > 0.5 ? shadowOcclusion(i.shadowCoord, i.pos.xy) : 1;

    // HoyoToon's shadow rate: half-Lambert with the cast shadow, times twice the light map AO and the vertex AO,
    // doubled again by the two-component dot, mapped into 0.15 to 1. The shadow turns lit where the unmapped
    // product reaches 0.5.
    float NoL = dot(n, l);
    float rate = min(1, (NoL * 0.5 + 0.5) * occlusion * 4 * lightTexel.g * vertexColor.r);
    rate = max(0.001, rate) * 0.85 + 0.15;
    float lit = toonStep(SRMI_LIGHT_AREA, rate);
    float band = smoothstep(SRMI_LIGHT_AREA - 0.17, SRMI_LIGHT_AREA - 0.045, rate) * (1 - lit);

    if (face > 0.5) {
        float2 faceLight = toonFaceLight();
        if ((flags & FLAG_LIGHT_MAP) != 0) {
            float2 faceUV = i.uv;
            if (faceLight.y >= 0) faceUV.x = 1 - faceUV.x;
            float threshold = lightMap.Sample(linearWrap, faceUV).a;
            lit = toonStep(1 - threshold, faceLight.x * 0.5 + 0.5);
        } else {
            lit = smoothstep(-0.35, -0.15, faceLight.x);
        }
        lit *= occlusion;
        band = 0;
    }

    float3 shade;
    if ((flags & FLAG_RAMP_MAP) != 0 && face < 0.5) {
        // HoyoToon samples the ramp at the shadow rate, in the row pair of the light map's material ID, and reads
        // the lit side from its last column.
        float rampV = 1 - (min(floor(8 * lightTexel.a), 7) * 2 + 1) * 0.0625;
        float3 shadowRamp = rampMap.SampleLevel(linearClamp, float2(rate, rampV), 0).rgb;
        float3 litRamp = rampMap.SampleLevel(linearClamp, float2(0.99, rampV), 0).rgb;
        shade = lerp(shadowRamp, litRamp, lit);
    } else {
        // A darker band right before the terminator, like the game's ramps.
        float3 shadowColor = SRMI_SHADOW_TINT;
        shade = lerp(lerp(shadowColor, shadowColor * shadowColor, band), 1, lit);
    }

    // A Blinn-Phong highlight past the light map's blue, faded in over the roughness and scaled by the shadow
    // rate: HoyoToon's with the character's colour, shininess, roughness and intensity of the material ID, else with
    // its default shininess and a filtered edge.
    float3 halfDirection = normalize(l + v);
    float NoH = max(0.01, dot(n, halfDirection));
    float3 specular;
    float3 rimColor = 1;
    if ((characterUse & CHARACTER_VALUES) != 0) {
        uint id = srmiMaterialIndex(lightTexel.a);
        float roughness = max(character[8 + id].w, 0.001);
        float t = saturate((rate * pow(NoH, character[id].w) - (1 - lightTexel.b) + roughness) / (2 * roughness));
        specular = character[id].rgb * (t * t * (3 - 2 * t)) * character[16 + id].w * 0.35 * characterScale;
        rimColor = character[16 + id].rgb;
    } else {
        float term = rate * pow(NoH, 10);
        float softness = max(0.02, fwidth(term));
        float edge = 1 - lightTexel.b - softness;
        specular = smoothstep(0, 1, (term - edge) / (2 * softness)) * 0.5 * SRMI_SPECULAR;
    }
    specular *= 1 - face;

    // The depth rim, masked by the light map's red and fading with distance.
    float rim = toonSilhouetteBand(i, v, 2) * lightTexel.r;
    rim *= SRMI_RIM_STRENGTH * max(0.5, saturate(1 / length(eye.xyz - i.worldPos))) * (1 - face);

    return albedo * shade + specular + rim * rimColor;
}

float toonOcclusion(VSOut i) {
    return toonShadow.x > 0.5 ? shadowOcclusion(i.shadowCoord, i.pos.xy) : 1;
}

// HoyoToon's ZZZ material defaults for a mod without a character's material values, which mods do not ship.
// Metallic is 1 so the light map's green marks metal, as the game's metal materials set it.
static const float ZZMI_ALBEDO_SMOOTHNESS = 0.1;
static const float ZZMI_METALLIC = 1;
static const float ZZMI_GLOSSINESS = 0.5;
static const float ZZMI_TOON_SPECULAR = 0.01;
static const float ZZMI_SHAPE_SOFTNESS = 0.1;
// Neutral texels: the light map holds the material ID in R, metallic in G and the specular mask in B; the material
// map opacity in R, smoothness in G and the emission mask in B; the normal map the normal in RG and the shadow bias
// in B, and on the face the SDF in R and the chin AO in A. The vertex colour holds the outline width in R and face
// flags in B.
static const float4 ZZMI_NEUTRAL_LIGHT = float4(178.0 / 255, 0, 0, 1);
static const float4 ZZMI_NEUTRAL_MATERIAL = float4(1, 0, 0, 1);
static const float4 ZZMI_NEUTRAL_DATA = float4(0.5, 0.5, 0.5, 1);
static const float4 ZZMI_NEUTRAL_COLOR = float4(0.5, 0.5, 0, 1);

uint zzmiMaterialIndex(float red) {
    return red >= 0.8 ? 0 : red >= 0.6 ? 1 : red >= 0.4 ? 2 : red >= 0.2 ? 3 : 4;
}

uint zzmiFaceMaterialIndex(float blue) {
    return min((uint)(blue * 255 + 0.5) & 3, 2);
}

// HJT's ZZZ lighting preset. The cast shadow selects the shadow band independently of the normal bias.
static const float3 ZZMI_SUN = float3(0.75473, 0.80521, 0.85);
static const float3 ZZMI_AMBIENT = float3(0.18039, 0.19216, 0.2);
static const float3 ZZMI_FRONT = float3(1, 0.97453, 0.87264);
static const float3 ZZMI_SSS = float3(1, 0.82311, 0.78774);
static const float3 ZZMI_SHADOW = float3(0.75102, 0.72245, 0.8);

float3 zzmiBodyTint(float shade, float3 shadowColor, float3 shallowColor) {
    const float w = ZZMI_ALBEDO_SMOOTHNESS;
    float3 fade = (3 * shade + float3(3, 1 - 1.5 * w, -1 - 4.5 * w)) / (2 - 3 * w);
    float shallow = (shade + 0.3333) / w + 0.5;
    float front = (shade - 0.3333) / w + 0.5;
    float3 dark = float3(0.67663, 0.63587, 0.75) * saturate(1 - fade.x)
                + ZZMI_SHADOW * saturate(min(1 - shallow, fade.x));
    float3 mid = float3(0.8, 0.68, 0.72138) * saturate(min(shallow, 1 - fade.y))
               + float3(1, 0.9, 0.935) * saturate(min(1 - front, fade.y));
    float3 bright = ZZMI_SSS * saturate(1 - abs(front - 1))
                  + ZZMI_FRONT * saturate(min(front - 1, 1 - fade.z)) + saturate(fade.z);
    return dark * shadowColor + mid * shallowColor + bright;
}

// Red encodes the face boundary, green its softness. Only the middle range of green mirrors with the light.
float3 zzmiFaceTint(float2 uv, float4 plain, float3 shadowColor, float3 bodyTint, bool faceSkin) {
    float2 light = toonFaceLight();
    float side = abs(light.y);
    float angle = atan2(side, light.x + 0.5 * side) / PI;
    if (light.y >= 0) uv.x = 1 - uv.x;
    float4 sdf = dataMap.Sample(linearWrap, uv);
    float green = sdf.g > 0.4 && sdf.g < 0.95 ? sdf.g : plain.g;
    float width = lerp(ZZMI_ALBEDO_SMOOTHNESS, 0.025, saturate((green - 0.5) * 2.5));
    if (green < 0.4 || green > 0.95) width = 0;
    float edge = 0.6 + (sdf.r * 1.2 - 0.6) / (1 + 4 * width);
    width = max(width, max(fwidth(edge), 0.0001));
    float distance = edge - angle;
    float shadow = saturate(1 - distance / width);
    float sss = saturate(1 - abs(distance / width - 1));
    float lit = saturate((distance - 2 * width) * 8);
    float front = saturate(1 - shadow - sss - lit);
    float3 tint = shadowColor * ZZMI_SHADOW * shadow + ZZMI_SSS * sss + ZZMI_FRONT * front + lit;
    return lerp(bodyTint, tint, faceSkin ? sdf.a : 1);
}

float3 zzmiCloth(float3 albedo, float NoL, float geometryNoL, bool flat) {
    float luminance = dot(albedo, float3(0.29, 0.6, 0.11));
    if (flat) return pow(albedo, 1 + 0.4 * luminance) * (1.05 - 0.05 * luminance);
    float detail = saturate(1 - 3 * (geometryNoL - NoL));
    float k = lerp((NoL * 0.5 + 0.5) * saturate(2 * detail * sqrt(detail)), saturate(NoL), 0.5);
    float3 contrast = pow(saturate(albedo), lerp(1.4375 + 0.2875 * luminance, 1, k));
    return lerp(albedo, contrast, 0.5 + 0.5 * saturate(geometryNoL));
}

float zzmiSpecular(float3 n, float3 l, float3 v, float mask, float smoothness, float shade, float toonSpecular) {
    float3 halfDirection = l + v;
    halfDirection *= rsqrt(max(dot(halfDirection, halfDirection), 1e-6));
    float NoH = dot(n, halfDirection);
    float nl = saturate(dot(n, l) * 0.75 + 0.25);
    float lh = saturate(dot(l, halfDirection) * 0.75 + 0.25);
    float lh2 = max(0.1, lh * lh);
    if ((flags & FLAG_HAIR) != 0) {
        float shape = saturate(shade * 1.5 - 0.5);
        float band = saturate((mask - 1 + shape * shape * saturate(NoH)) / ZZMI_SHAPE_SOFTNESS);
        return 100 * nl * min(1, 0.166663 / lh2) * band;
    }

    float nh = saturate(NoH * 0.75 + 0.25);
    float a = (1 - smoothness) * (1 - smoothness);
    float d = nh * nh * (a * a - 1) + 1.00001;
    float distribution = a * a / (d * d * lh2 * (4 * a + 2));
    float lobe = saturate(distribution - smoothness) * nl / max(1e-5, a);
    return 100 * saturate(10 * lobe * toonSpecular) * mask;
}

// HoyoToon's fresnel rim: brighter toward the camera-facing light and on upward normals, wider off skin, tinted by
// the sun colour normalized to its brightness.
float3 zzmiRim(float3 n, float3 v, float3 l, bool skin) {
    float frontLight = pow(dot(v, l) * 0.5 + 0.5, 4);
    float upward = lerp(n.y, 1, 0.5) * 0.5 + 0.5;
    upward = saturate(skin ? upward : upward * upward);
    upward = upward * upward * (3 - 2 * upward);
    float upward5 = pow(upward, 5);
    upward *= skin ? 1 - 0.5 * upward5 : 0.9 + 0.1 * upward5;
    float weight = (frontLight * 0.5 + 0.5) * upward;

    float2 fresnel = saturate((1 - dot(v, n) - float2(0.70833, 0.45833)) * float2(5, 3.33333));
    fresnel = fresnel * fresnel * (3 - 2 * fresnel);
    float rim = weight * (skin ? fresnel.x : fresnel.y);
    rim *= 1 + 0.5 * rim * rim;

    float3 sun = float3(1.0, 0.92, 0.9);
    float grey = skin ? dot(sun, 0.33) : dot(sun, float3(0.3, 0.6, 0.1));
    sun = skin ? sun : grey;
    sun = pow(sun, 8);
    sun *= grey / (6.1e-5 + dot(sun, 0.7));
    sun = lerp(sun, 1, pow(frontLight, 20));
    return rim * sun;
}

float3 zzmiToon(VSOut i, float3 n, float3 geometryNormal, float3 v, float3 albedo) {
    float3 l = toonLight.xyz;
    float4 lightTexel = (flags & FLAG_LIGHT_MAP) != 0 ? lightMap.Sample(linearWrap, i.uv) : ZZMI_NEUTRAL_LIGHT;
    float4 materialTexel = (flags & FLAG_MATERIAL_MAP) != 0 ? materialMap.Sample(linearWrap, i.uv)
                                                            : ZZMI_NEUTRAL_MATERIAL;
    bool vertexColors = (flags & FLAG_VERTEX_COLOR) != 0;
    float4 vertexColor = vertexColors ? i.color : ZZMI_NEUTRAL_COLOR;
    uint tags = (uint)(vertexColor.b * 255 + 0.5);
    bool face = (flags & FLAG_FACE) != 0;
    bool flat = (tags & ZZMI_FLAT) != 0;
    bool faceSkin = (tags & ZZMI_FACE_SURFACE) != 0;
    float2 uv = face && vertexColors && (flags & FLAG_UV1) != 0 && !faceSkin ? i.uv1 : i.uv;
    float4 normalData = (flags & FLAG_DATA_MAP) != 0 ? dataMap.Sample(linearWrap, uv) : ZZMI_NEUTRAL_DATA;
    uint id = face ? zzmiFaceMaterialIndex(vertexColor.b) : zzmiMaterialIndex(lightTexel.r);
    bool skin = face || id == 0;
    float3 shadowColor = (characterUse & CHARACTER_SHADOW) != 0 ? character[id].rgb : ZZMI_SHADOW_BRIGHTNESS;
    float3 shallowColor = (characterUse & CHARACTER_SHALLOW) != 0 ? character[5 + id].rgb : ZZMI_SHALLOW_BRIGHTNESS;

    float NoL = dot(n, l);
    float height = saturate(n.y + 1.5 - 0.5 * min(3 * l.y, 1));
    float heightBlend = vertexColors && !flat ? vertexColor.a : 0;
    float shade = lerp(NoL, (NoL + 1) * height - 1, heightBlend) + normalData.b * 4 - 2;
    float3 tint = zzmiBodyTint(shade, shadowColor, shallowColor);
    if (face && (flags & FLAG_DATA_MAP) != 0) {
        tint = zzmiFaceTint(uv, normalData, shadowColor, tint, faceSkin);
    }
    float visibility = lerp(1, saturate(4 * toonOcclusion(i)), 0.8 * smoothstep(0.05, 0.35, NoL));
    float3 light = ZZMI_SUN * lerp(ZZMI_SHADOW * shadowColor, tint, visibility);
    float3 base = skin ? albedo : zzmiCloth(albedo, NoL, dot(geometryNormal, l), flat);
    float3 color = light * base + ZZMI_AMBIENT * albedo;
    if (!face) {
        bool values = (characterUse & CHARACTER_VALUES) != 0;
        float intensity = values ? character[20].x * characterScale : ZZMI_SPECULAR_INTENSITY;
        float smoothness = materialTexel.g * (values ? character[20].y : ZZMI_GLOSSINESS);
        float metal = lightTexel.g * (values ? character[20].z : ZZMI_METALLIC);
        float toonSpecular = values ? character[id].w : ZZMI_TOON_SPECULAR;
        float3 specularTint = values ? character[10 + id].rgb : 1;
        float lobe = zzmiSpecular(n, l, v, lightTexel.b, smoothness, shade, toonSpecular);
        color *= 1 - 0.96 * metal;
        color += light * lerp(0.04, base, metal) * specularTint * (lobe * intensity * visibility);
    }

    float rimStrength = (1 - i.zzmiMouthInterior) * ZZMI_RIM_STRENGTH;
    color += zzmiRim(n, v, l, skin) * rimStrength * toonSilhouetteBand(i, v, 4) * saturate(NoL * 10);
    return color + albedo * saturate((materialTexel.b - 0.2) * 1.25) * ZZMI_EMISSION;
}

// The V1 normal map packs metal in B and roughness in A. V2 moves metal to TypeMask G.
float3 wwmiSpecular(float3 albedo, float NoH, float mask, float4 normalData, float4 typeMask) {
    float metal = wwmiFTM != 0 ? saturate(typeMask.g / 0.9) : step(0.85, normalData.b);
    float rough = saturate(normalData.a / (wwmiFTM != 0 ? 0.9 : 1));
    float gloss = 1 - pow(rough, 0.1);
    float lobe = pow(NoH, 1 + 999 * gloss);
    float3 f0 = lerp(0.04, albedo, metal);
    float energy = 0.1 + 19.9 * gloss;
    return f0 * (energy * lobe * mask);
}

float3 wwmiToon(VSOut i, float3 n, float3 v, float3 albedo, float diffuseAlpha) {
    float3 l = toonLight.xyz;
    bool face = (flags & FLAG_FACE) != 0;
    bool hair = (flags & FLAG_HAIR) != 0;
    bool packed = (flags & FLAG_PACKED_MASK) != 0;
    float4 typeMask = (flags & FLAG_MATERIAL_MAP) != 0 ? materialMap.Sample(linearWrap, i.uv) : 0;
    float NoL = dot(n, l);
    float NoV = saturate(dot(n, v));
    float halfLambert = NoL * 0.5 + 0.5;
    float3 halfDirection = l + v;
    float NoH = saturate(dot(n, halfDirection) * rsqrt(max(dot(halfDirection, halfDirection), 1e-6)));
    float width = WWMI_SHADOW_WIDTH;
    float lit, rampU;
    float3 specular = 0;
    bool skin = face || (!hair && wwmiFTM == 0 && typeMask.r > 0.9);

    if (face) {
        float2 light = toonFaceLight();
        if (packed) {
            float2 uv = i.uv;
            if (light.y >= 0) uv.x = 1 - uv.x;
            float4 sdf = lightMap.Sample(linearWrap, uv);
            // FaceLogic uses two edges: R/A for the hard band, B for the continuous ramp coordinate.
            float angle = light.x * 0.5 + 0.5;
            lit = toonStep(WWMI_SHADOW_PROCESS, (angle + 0.5 * (sdf.r + sdf.a)) * 0.5, width);
            rampU = saturate((angle + pow(sdf.b, 1.5)) * 0.5 + 0.5 - WWMI_SHADOW_PROCESS);
        } else {
            lit = smoothstep(-0.35, -0.15, light.x);
            rampU = lit;
        }
    } else {
        float4 lightTexel = (flags & FLAG_LIGHT_MAP) != 0 ? lightMap.Sample(linearWrap, i.uv) : 1;
        float mask = (flags & FLAG_LIGHT_BC4) != 0 ? lightTexel.r : lightTexel.g;
        if ((flags & FLAG_LIGHT_SIGNED) != 0) mask = mask * 0.5 + 0.5;
        // V2SolidShadowX divides the baked coverage by an additional solid shadow threshold of 0.2.
        float coverage = saturate(diffuseAlpha * (wwmiFTM != 0 ? 10 : 2));
        if (hair && packed) {
            float boost = smoothstep(0.2, 1, mask);
            float hairLight = halfLambert + 0.42 * boost;
            coverage *= saturate(mask / 0.2);
            lit = toonStep(WWMI_SHADOW_PROCESS, hairLight, width) * coverage;
            rampU = 0;
            specular = 0.1 * saturate(lightTexel.r + NoV - 1) * lit;
        } else {
            // LightMask shifts the terminator toward the viewer on grazing surfaces.
            float offset = (0.15 + 0.25 * dot(l, v) * (1 - abs(v.y))) * (1 - NoV);
            float edge = WWMI_SHADOW_PROCESS + offset;
            coverage *= mask;
            lit = toonStep(edge, halfLambert, width) * coverage;
            rampU = saturate(halfLambert + 0.5 - edge);
            rampU = lerp(min(rampU, 0.4), rampU, coverage);
            if ((flags & FLAG_DATA_MAP) != 0 && (flags & FLAG_EYE) == 0) {
                float4 normalData = dataMap.Sample(linearWrap, i.uv);
                specular = wwmiSpecular(albedo, NoH, lit * halfLambert, normalData, typeMask);
            }
        }
    }

    float visibility = toonOcclusion(i);
    lit *= visibility;
    float3 subsurface = skin ? float3(0.9387, 0.6038, 0.4072) : 1;
    if (skin && (flags & FLAG_RAMP_MAP) != 0) {
        // Original textures arrive bottom-up. The skin row is the first of five in viewer texture space.
        float3 ramp = srgbToLinear(rampMap.SampleLevel(linearClamp, float2(rampU * visibility, 0.1), 0).rgb);
        subsurface = lerp(subsurface, ramp, typeMask.g);
    }
    float3 shadow = lerp(WWMI_SHADOW_BRIGHTNESS, 1, 0.3) * lerp(1, subsurface, 0.5);
    float3 color = albedo * lerp(shadow, 1, lit);

    // Resonance Toolkit's Rim and DarknessBoost preserve the material colour at the silhouette.
    float facing = smoothstep(-0.2, 0, NoL);
    float denom = 1 + 0.8 * NoH * NoH;
    float rimLobe = (1 - dot(l, v)) * (1.12 * facing + 0.08) + 0.3 * facing / (PI * denom * denom);
    float3 rimTint = albedo * (1.5 - 1.4 * smoothstep(0, 0.833, albedo));
    float3 rim = 4 * rimTint * rimLobe * toonSilhouetteBand(i, v, 4);
    if (materialFinish.x > 0) {
        float region = step(materialFinish.x, highlightMap.Sample(linearWrap, i.uv).r);
        float exposed = step(materialFinish.x, typeMask.r);
        float sleeve = (1 - exposed) * materialFinish.w;
        float surface = exposed * (materialFinish.y * pow(NoH, 28) + materialFinish.z * pow(NoH, 96));
        color += visibility * region * (surface + sleeve * pow(NoH, 48)) * saturate(NoL);
    }
    return color + visibility * (specular * WWMI_SPECULAR + rim * WWMI_RIM_STRENGTH);
}

static const float EFMI_FACE_OUTLINE_DEPTH_OFFSET = 0.0236;
static const uint EFMI_IRIS = 2;
static const uint EFMI_SHADOW_LUT = 4;
static const uint EFMI_EYE_MATCAP = 8;
static const uint EFMI_METALLIC = 16;
Texture2D efmiShadowLUT : register(t26);
Texture2D efmiEyeMatCap : register(t27);

float efmiLuma(float3 color) { return dot(color, float3(0.212673, 0.715152, 0.072175)); }

float3 efmiToneMap(float3 color) {
    // Warfarin Studio's character look operates in ACEScg before the display transfer.
    const float3x3 toAP1 = float3x3(
        0.613192, 0.339512, 0.047366,
        0.070206, 0.916336, 0.013450,
        0.020619, 0.109568, 0.869606);
    const float3x3 fromAP1 = float3x3(
        1.705052, -0.621791, -0.083259,
        -0.130257, 1.140803, -0.010548,
        -0.024003, -0.128969, 1.152972);
    const float3 luminance = float3(0.272229, 0.674082, 0.053689);
    float3 scene = max(mul(toAP1, color), 0);
    scene *= lerp(0.895, 1, smoothstep(0, 0.3, dot(scene, luminance)));
    scene = max(0, lerp(dot(scene, luminance), scene, 1.08));

    float3 mapped = scene * (2.785085 * scene + 0.107772) / (scene * (2.936045 * scene + 0.887122) + 0.806889);
    float3 rgb = mul(fromAP1, lerp(dot(mapped, luminance), mapped, 0.93));
    float peak = max(rgb.r, max(rgb.g, rgb.b));
    float highlight = saturate((dot(scene, luminance) - 0.5) / 1.5);
    return saturate(lerp(rgb, saturate(rgb / max(peak, 1e-5)), highlight));
}

float4 efmiRamp(float cosine, bool hair) {
    float x = clamp(cosine, -1, 1);
    float u = x * 0.5 + 0.5;
    if ((flags & FLAG_RAMP_MAP) != 0) {
        return rampMap.SampleLevel(linearClamp, float2(clamp(u, 0.002, 0.998), 0.5), 0);
    }
    if (hair) {
        float y = saturate((x - 0.25) / 0.75);
        return float4(1, 1, 1, y * y * (3 - 2 * y));
    }
    return float4(1, 1, 1, smoothstep(0.5 - EFMI_SOFTNESS - 0.001, 0.5 + EFMI_SOFTNESS + 0.001, u));
}

float3 efmiRampTint(float3 color, float3 ramp) {
    float chroma = max(ramp.r, max(ramp.g, ramp.b)) - min(ramp.r, min(ramp.g, ramp.b));
    float3 tinted = color * lerp(1, ramp, chroma);
    return tinted * clamp(efmiLuma(color) / max(efmiLuma(tinted), 0.001), 0, 1.5);
}

float3 efmiShadowColor(float3 albedo) {
    if ((characterUse & EFMI_SHADOW_LUT) != 0) {
        uint width, height;
        efmiShadowLUT.GetDimensions(width, height);
        if (height > 1 && width == height * height) {
            // Original textures are flipped on load. Blue slices run left to right and green rises downwards.
            float3 coord = linearToSrgb(albedo) * (height - 1);
            float2 slices = min(floor(coord.b) + float2(0, 1), height - 1);
            float2 u = (slices * height + coord.r + 0.5) / width;
            float v = (coord.g + 0.5) / height;
            float3 lo = efmiShadowLUT.SampleLevel(linearClamp, float2(u.x, v), 0).rgb;
            float3 hi = efmiShadowLUT.SampleLevel(linearClamp, float2(u.y, v), 0).rgb;
            return srgbToLinear(lerp(lo, hi, frac(coord.b)));
        }
    }
    float2 shadow = (characterUse & CHARACTER_VALUES) != 0 ? character[0].xy : float2(0.5, 1);
    return max(0, lerp(efmiLuma(albedo), albedo, shadow.y)) * shadow.x;
}

void efmiTones(float3 albedo, out float3 shadowTone, out float3 deepTone) {
    // The viewer's neutral shadow brightness is 0.5.
    shadowTone = efmiShadowColor(albedo) * (2 * EFMI_SHADOW_BRIGHTNESS) * 0.96 * efmiSkinLight.w;
    deepTone = 0.65 * shadowTone;
    float deepLuma = efmiLuma(deepTone);
    deepTone = deepLuma + 1.2 * (deepTone - deepLuma);
}

float3 efmiIrradiance(float3 n, float lit, bool skin) {
    float3 light = skin ? efmiSkinLight.rgb : efmiLight.rgb;
    float3 shadowTint = skin ? efmiSkinShadowTint.rgb : efmiShadowTint.rgb;
    float sky = skin ? 0.725 : saturate(n.y + 0.15) * 1.5 + 0.5;
    float3 main = light * EFMI_BRIGHTNESS;
    return lerp(shadowTint, 1, lit) * sky * 0.2877 * light + lerp(efmiLuma(main), main, lit);
}

float efmiSceneRim(float3 worldPos, float3 normal, float width) {
    float4 clip = mul(viewProj, float4(worldPos, 1));
    if (clip.w <= 0) return 0;
    float2 uv = clip.xy / clip.w * float2(0.5, -0.5) + 0.5;
    float2 direction = mul((float3x3)view, normal).xy;
    direction *= rsqrt(max(dot(direction, direction), 1e-8));
    uint w, h;
    efmiSceneDepth.GetDimensions(w, h);
    if (w == 0 || h == 0) return 0;
    w = min(w, (uint)viewport.z);
    h = min(h, (uint)viewport.w);
    direction.x *= sign(proj[0][0]) * (float)h / w;
    uv += direction * float2(1, -1) * width * 0.006;
    int2 pixel = clamp(int2(uv * float2(w, h)), int2(0, 0), int2(w - 1, h - 1));
    float depth = efmiSceneDepth.Load(int3(pixel, 0));
    float denominator = depth + proj[2][2];
    float behind = proj[2][3] / denominator;
    return smoothstep(0, 1, (behind - clip.w - 0.1) * 10);
}

float3 efmiFinish(float3 color, float3 albedo, float3 n, float3 v, float3 worldPos,
                  float3 rimNormal, float faceRim, float faceMask) {
    if ((flags & (FLAG_RAMP_MAP | FLAG_HAIR | FLAG_EYE)) != 0) {
        float luma = efmiLuma(color);
        float vivid = clamp(luma - 0.5, 0, 0.5);
        color = luma + (color - luma) * (vivid * vivid + 1);
    }
    if ((flags & FLAG_EYE) != 0 || EFMI_RIM_STRENGTH == 0) return color;
    float3 cameraBack = view[2].xyz;
    float grazing = 1 - abs(dot(n, v));

    [loop] for (uint i = 0; i < (uint)efmiLight.w; i++) {
        float4 position = efmiRimLights[i * 4];
        float4 light = efmiRimLights[i * 4 + 1];
        float4 direction = efmiRimLights[i * 4 + 2];
        float4 cone = efmiRimLights[i * 4 + 3];
        float3 toLight = position.xyz - worldPos;
        float distanceSquared = max(dot(toLight, toLight), 1e-8);
        toLight *= rsqrt(distanceSquared);
        float t = distanceSquared * position.w * position.w;
        float attenuation = light.w < 0 ? pow(saturate(1 - t * t), 2) / (distanceSquared + 1)
                                         : pow(saturate(1 - t), light.w);
        if (cone.y > 0) attenuation *= pow(saturate((dot(toLight, -direction.xyz) - cone.x) * cone.y), 2);
        if (attenuation <= 0.0001) continue;

        float3 screen = toLight - cameraBack * dot(toLight, cameraBack);
        float lengthSquared = dot(screen, screen);
        float side = lengthSquared > 1e-10 ? saturate(dot(n, screen * rsqrt(lengthSquared))) : 0;
        float width = direction.w;
        float band = smoothstep(0.8 - 0.6 * width, 0.9 - 0.4 * width, grazing);
        if ((flags & FLAG_EFMI_SKIN) != 0) {
            band = lerp(band, faceMask, saturate(10 * width - 3)) * faceRim;
        } else if ((flags & FLAG_HAIR) != 0) {
            band = efmiSceneRim(worldPos, n, width);
        }
        float facing = saturate(dot(rimNormal, toLight) + 1);
        color += attenuation * band * light.rgb * side * facing *
                 lerp(0.5, albedo * 0.96, cone.z) * EFMI_RIM_STRENGTH;
    }
    return color;
}

float efmiFaceLighting(float3 light, float2 uv, float3 forward, float3 right) {
    float2 local = float2(dot(light, right), dot(light, forward));
    local /= max(length(local), 0.0001);
    if ((flags & FLAG_EFMI_SDF) == 0) return local.y;
    float2 mirrored = float2(local.x < 0 ? uv.x : 1 - uv.x, uv.y);
    float2 sdf = efmiSDFMap.Sample(linearClamp, mirrored).rg;
    float threshold = clamp(0.5 - 0.5 * local.y, 0.001, 0.999);
    float covered = smoothstep(max(2 * threshold - 1, 0), min(2 * threshold, 1), 0.5 * (sdf.r + sdf.g));
    return 2 * covered - 1 + max(local.y, 0);
}

float3 efmiToon(VSOut i, float3 n, float3 geometryNormal, float3 v, float3 albedo, float diffuseAlpha) {
    float3 l = toonLight.xyz;
    float3 cameraBack = view[2].xyz;
    bool face = (flags & FLAG_FACE) != 0;
    bool skin = (flags & FLAG_EFMI_SKIN) != 0;
    bool hair = (flags & FLAG_HAIR) != 0;
    bool eye = (flags & FLAG_EYE) != 0;
    float4 packedMap = float4(0, 1, 1, 0.5);
    if (!skin && !eye && (flags & FLAG_LIGHT_MAP) != 0) {
        packedMap = lightMap.Sample(linearWrap, i.uv);
    } else if ((characterUse & CHARACTER_VALUES) != 0) {
        packedMap = float4(character[1].x, character[0].z, 1, character[0].w);
    }
    float3 eyeTint = 1;
    float3 eyeReflection = 0;
    if ((characterUse & EFMI_IRIS) != 0) {
        float2 xy = frac(i.uv) * 2 - 1;
        float radiusSquared = dot(xy, xy);
        bool iris = radiusSquared < 1;
        eyeTint = (iris ? 1 : character[2].rgb) * lerp(1, character[3].rgb, diffuseAlpha);
        if ((characterUse & EFMI_EYE_MATCAP) != 0) {
            float3 dome = float3(-xy * character[1].y, sqrt(saturate(1 - radiusSquared)));
            float3 reflection = perturbNormal(n, 1, i.worldPos, i.uv, iris ? dome : float3(0, 0, 1));
            float2 uv = mul((float3x3)view, reflection).xy * 0.5 + 0.5;
            float4 cap = efmiEyeMatCap.SampleLevel(linearClamp, uv, 0);
            eyeReflection = iris ? srgbToLinear(cap.rgb) * character[4].a + cap.a * character[4].rgb : 0;
            float3 irisNormal = float3(-0.125 * dome.xy, dome.z);
            n = perturbNormal(n, 1, i.worldPos, i.uv, iris ? irisNormal : float3(0, 0, 1));
        }
    }
    float occlusion = eye ? 1 : efmiShadow(i.worldPos, geometryNormal);
    float surfaceCosine = dot(n, l) + EFMI_RANGE_BIAS;
    float cameraFacing = efmiRamp(dot(n, cameraBack), hair).a * packedMap.b * occlusion;
    float viewCosine = saturate(dot(n, v));
    float faceRim = 0;
    float faceRimMask = 0;
    float maskCoverage = skin ? diffuseAlpha : packedMap.b;
    float3 litTone = albedo * eyeTint;
    float3 right = 0;
    float edge = 1;
    if (face) {
        float3 forward = normalize(mul((float3x3)world, faceForward.xyz));
        right = normalize(mul((float3x3)world, efmiFaceRight.xyz));
        float4 mask = (flags & FLAG_MATERIAL_MAP) != 0 ? materialMap.Sample(linearWrap, i.uv) : float4(1, 0, 1, 0);
        edge = mask.g;
        surfaceCosine = lerp(efmiFaceLighting(l, i.uv, forward, right), surfaceCosine, edge);
        float2 cameraHead = float2(dot(cameraBack, right), dot(cameraBack, forward));
        float facing = cameraHead.y / max(length(cameraHead), 0.0001);
        occlusion = lerp(1, occlusion, max(mask.b * smoothstep(0, 1, 1.5 - 2 * facing), edge));
        cameraFacing = diffuseAlpha * lerp(1, occlusion, edge);
        float edgeTint = mask.r * lerp(0.7, 0.3, mask.b) * lerp(saturate(facing + 0.5), 1, edge);
        litTone *= lerp(1, float3(0.637, 0.376, 0.296), saturate(0.85 * (1 - viewCosine) * edgeTint));
        faceRim = smoothstep(0.9, 1, abs(facing));
        faceRimMask = mask.a;
    } else if (skin) {
        cameraFacing = diffuseAlpha * occlusion;
    }
    float4 ramp = efmiRamp(surfaceCosine, hair);
    float lit = min(ramp.a, min(maskCoverage, occlusion));

    float3 shadowTone, deepTone;
    efmiTones(albedo, shadowTone, deepTone);
    float3 surface = lerp(deepTone, shadowTone, saturate(ramp.a + cameraFacing));
    surface = efmiRampTint(lerp(surface, litTone * 0.96, lit), ramp.rgb);
    float3 irradiance = efmiIrradiance(n, lit, skin);
    bool metal = (characterUse & EFMI_METALLIC) != 0;
    if (metal && (flags & FLAG_RAMP_MAP) == 0) surface *= 1 - packedMap.r;
    float3 toon = surface * irradiance;
    float3 highlightLight = irradiance * lerp(efmiSkinLight.w, 1, lit) * (0.5 + 0.5 * lit);
    toon += eyeReflection * highlightLight;
    if (face && (flags & FLAG_HIGHLIGHT_MAP) != 0) {
        float2 highlightUV = i.uv + float2(-dot(v, right) * 0.03, 0);
        toon += highlightMap.Sample(linearWrap, highlightUV).rgb * highlightLight;
    }

    if (!eye) {
        float roughness = 1 - packedMap.a;
        float alpha = max(roughness * roughness, 0.007812);
        // Filter the specular lobe over the pixel's normal variation.
        float3 dx = ddx(n), dy = ddy(n);
        float variance = 0.3 * (dot(dx, dx) + dot(dy, dy));
        float alphaSquared = saturate(alpha * alpha + min(variance, 0.2));
        alpha = sqrt(alphaSquared);
        float3 specularHalf = normalize(l + 2 * normalize(float3(cameraBack.x, l.y, cameraBack.z)) + 3 * v);
        float halfCosine = dot(n, specularHalf);
        float distribution = halfCosine * halfCosine * (alphaSquared - 1) + 1;
        distribution *= distribution;
        distribution = distribution != alphaSquared ? alphaSquared / distribution : 1;
        float3 reflectance = lerp(0.04 * packedMap.g * edge, albedo, packedMap.r);
        float specular = clamp(distribution * 0.5 / (2 * viewCosine + alpha + 0.0001) - 0.000061, 0, 20);
        toon += highlightLight * specular * reflectance * EFMI_SPECULAR;
        if (metal) {
            float2 dfg = dfgLUT.SampleLevel(linearClamp, float2(roughness, viewCosine), 0);
            float radiance = environmentRadiance(reflect(-v, n), roughness);
            float3 indirect = radiance * (reflectance * dfg.x + dfg.y);
            toon += indirect * efmiShadowTint.rgb * lerp(efmiSkinLight.w, 1, lit) * EFMI_SPECULAR;
        }
    }
    float3 radial = i.worldPos - mul(world, float4(0, 0, 0, 1)).xyz;
    radial.y = 0.000061;
    return efmiFinish(toon, albedo, n, v, i.worldPos, skin ? n : normalize(radial), faceRim, faceRimMask);
}

Texture2D expressionAtlas : register(t18);
Texture2D matCapMaps[6] : register(t19);

float3 applyMatCap(float3 color, float2 sphereUV, float2 uv, uint layer,
                   Texture2D reflectionMap, Texture2D maskMap) {
    float4 settings = matCaps[layer];
    if (settings.y <= 0) return color;
    float factor = settings.y;
    if ((matCapMasks & (1u << layer)) != 0)
        factor *= maskMap.Sample(linearWrap, uv).r * settings.w;
    float3 reflection = reflectionMap.Sample(linearClamp, sphereUV).rgb;
    if ((matCapSRGB & (1u << layer)) != 0) reflection = srgbToLinear(reflection);
    reflection *= settings.z == 0 ? 1 : settings.z;
    uint mode = (uint)settings.x;
    if (mode == 0) return lerp(color, reflection, factor);
    if (mode == 1) return color + reflection * factor;
    if (mode == 2) return color + (1 - color) * reflection * factor;
    return color * lerp(1, reflection, factor);
}

float3 applyMatCaps(float3 color, float3 normal, float2 uv) {
    if (matCaps[0].y <= 0 && matCaps[1].y <= 0 && matCaps[2].y <= 0) return color;
    float2 sphereUV = mul((float3x3)view, normal).xy * float2(0.5, -0.5) + 0.5;
    color = applyMatCap(color, sphereUV, uv, 0, matCapMaps[0], matCapMaps[1]);
    color = applyMatCap(color, sphereUV, uv, 1, matCapMaps[2], matCapMaps[3]);
    return applyMatCap(color, sphereUV, uv, 2, matCapMaps[4], matCapMaps[5]);
}

float4 ahaExpression(float2 uv) {
    uint cell = expressionTile - 1;
    // UV1 spans the face. Both eyes share a mirrored quarter-width tile; the mouth is centred on the face.
    float2 local = cell < 8 ? float2(abs(uv.x - 0.5), 0.71 - uv.y) : float2(uv.x - 0.375, 0.51 - uv.y);
    if (any(local < 0) || any(local >= 0.25)) return 0;
    float2 topDown = float2(cell % 4, cell / 4) * 0.25 + local;
    return expressionAtlas.Sample(linearClamp, textureUV(topDown));
}

float4 decodeDiffuse(float2 uv) {
    float4 c = diffuseMap.Sample(linearWrap, uv);
    if ((flags & FLAG_MAP_SIGNED) != 0) c = c * 0.5 + 0.5;
    if ((flags & FLAG_MAP_BC4) != 0) c = float4(c.rrr, 1);
    return c;
}

float4 shadeSurface(VSOut i, bool front) {
    if (eyeSpecular != 0) {
        float4 highlight = diffuseMap.Sample(linearWrap, i.uv);
        if ((flags & FLAG_INVERT_ALPHA) != 0) highlight.a = 1 - highlight.a;
        return float4(highlight.rgb * highlight.a, highlight.a);
    }
    if ((flags & FLAG_EFMI_OVERLAY) != 0) {
        float mask = (flags & FLAG_DIFFUSE) != 0 ? diffuseMap.Sample(linearWrap, textureUV(i.uv)).g : 1;
        return float4(linearToSrgb(lerp(1, srgbToLinear(tint.rgb), tint.a * mask)), 1);
    }
    if ((flags & FLAG_MULTIPLY) != 0) return float4(tint.rgb, 1);

    float4 albedo = 1;
    // The emission mask is the texture's own alpha, before the inversion for maps that store opacity inverted.
    float emissionMask = 1;
    float diffuseAlpha = 1;
    if ((flags & FLAG_DIFFUSE) != 0) {
        float4 c = decodeDiffuse(i.uv);
        emissionMask = c.a;
        diffuseAlpha = (flags & FLAG_INVERT_ALPHA) != 0 ? 1 - c.a : c.a;
        if ((flags & FLAG_COVERAGE) != 0) {
            albedo = float4(0.02, 0.02, 0.02, c.r);
        } else {
            albedo = float4((flags & FLAG_DIFFUSE_SRGB) != 0 ? srgbToLinear(c.rgb) : c.rgb, 1);
        }
    }
    if (expressionTile != 0) {
        float4 expression = ahaExpression(i.uv1);
        albedo.rgb = lerp(albedo.rgb, srgbToLinear(expression.rgb), expression.a);
    }
    if ((flags & FLAG_OVERLAY_COLOR) != 0) albedo.rgb = srgbToLinear(i.color.rgb);
    albedo.rgb *= tint.rgb;
    if ((flags & FLAG_TRANSLUCENT) != 0) albedo.a = tint.a;

    // Back faces only reach here on double-sided meshes, which light them from their own side.
    float face = front ? 1 : -1;
    float3 v = normalize(eye.xyz - i.worldPos);
    float3 geometryNormal = normalize(i.normal) * face;
    if (surface.z != 0) {
        float diffuse = saturate(dot(geometryNormal, keyLight.xyz));
        float3 color = albedo.rgb * (0.66 + 0.42 * diffuse);
        return float4(linearToSrgb(color) * albedo.a, albedo.a);
    }
    float3 dxy = max(abs(ddx(geometryNormal)), abs(ddy(geometryNormal)));
    float3 n = geometryNormal;
    if ((flags & FLAG_NORMAL_MAP) != 0) {
        float3 mapN = sampleNormal(i.uv);
        n = (flags & FLAG_VERTEX_TANGENT) != 0 ? perturbNormalTangent(n, face, i, mapN)
                                                : perturbNormal(n, face, i.worldPos, i.uv, mapN);
    }

    uint mode = toonMode();
    if (mode != 0) {
        float3 toon;
        if (mode == TOON_SRMI) toon = srmiToon(i, n, v, albedo.rgb);
        else if (mode == TOON_ZZMI) toon = zzmiToon(i, n, geometryNormal, v, albedo.rgb);
        else if (mode == TOON_WWMI) toon = wwmiToon(i, n, v, albedo.rgb, diffuseAlpha);
        else if (mode == TOON_EFMI) toon = efmiToon(i, n, geometryNormal, v, albedo.rgb, emissionMask);
        else toon = gimiToon(i, n, v, albedo.rgb, (flags & FLAG_COVERAGE) != 0 ? albedo.a : emissionMask);
        toon = applyMatCaps(toon, n, i.uv);
        if (mode == TOON_GIMI) toon = genshinToneMap(toon);
        if (mode == TOON_EFMI) toon = efmiToneMap(toon);
        return float4(linearToSrgb(toon) * albedo.a, albedo.a);
    }

    // Only ZZMI sets these flags without toon shading: green of its light map is metalness and green of its
    // material map smoothness.
    float metalness = (flags & FLAG_LIGHT_MAP) != 0 ? lightMap.Sample(linearWrap, i.uv).g : surface.x;
    float baseRoughness = (flags & FLAG_MATERIAL_MAP) != 0 ? 1 - materialMap.Sample(linearWrap, i.uv).g : surface.y;
    float roughness = min(max(baseRoughness, 0.0525) + max(max(dxy.x, dxy.y), dxy.z), 1);
    float3 diffuse = albedo.rgb * (1 - metalness);
    float3 f0 = lerp(0.04, albedo.rgb, metalness);
    float dotNV = saturate(dot(n, v));
    float2 dfg = dfgLUT.SampleLevel(linearClamp, float2(roughness, dotNV), 0);
    float3 compensation = 1 + f0 * (1 / (dfg.x + dfg.y) - 1);

    float3 color = directLight(keyLight, n, v, diffuse, f0, compensation, roughness);
    color += directLight(fillLight, n, v, diffuse, f0, compensation, roughness);

    float3 singleDielectric, multiDielectric, singleMetallic, multiMetallic;
    multiscattering(dfg, 0.04, singleDielectric, multiDielectric);
    multiscattering(dfg, albedo.rgb, singleMetallic, multiMetallic);
    float3 dielectricScattering = singleDielectric + multiDielectric;

    float3 irradiance = shading.x + lerp(groundLight.rgb, skyLight.rgb, n.y * 0.5 + 0.5);
    color += irradiance * diffuse / PI * (1 - dielectricScattering);

    float3 reflected = normalize(lerp(reflect(-v, n), n, pow(roughness, 4)));
    float radiance = environmentRadiance(reflected, roughness);
    float cosineWeightedIrradiance = environmentRadiance(n, 1);
    float3 single = lerp(singleDielectric, singleMetallic, metalness);
    float3 multi = lerp(multiDielectric, multiMetallic, metalness);
    color += radiance * single + multi * cosineWeightedIrradiance;
    color += diffuse * (1 - dielectricScattering) * cosineWeightedIrradiance;

    color = applyMatCaps(color, n, i.uv);
    uint tone = (uint)shading.w;
    if (tone == TONE_NEUTRAL) color = neutralToneMapping(color * shading.z);
    else if (tone == TONE_ACES) color = acesFilmicToneMapping(color * shading.z);
    color = linearToSrgb(color);
    return float4(color * albedo.a, albedo.a);
}

float4 ps_main(VSOut i, bool front : SV_IsFrontFace) : SV_Target {
    if (cutout(i.uv, i.uv1)) discard;
    return shadeSurface(i, front);
}

float4 ps_main_opaque(VSOut i, bool front : SV_IsFrontFace) : SV_Target {
    return shadeSurface(i, front);
}

struct OutlineOut {
    float4 pos : SV_Position;
    float2 uv : TEXCOORD0;
    float facing : TEXCOORD1;
    float width : TEXCOORD2; // vertex colour alpha, below 0.05 of which Star Rail draws no outline
    float3 normal : NORMAL;  // the hull's smoothed normal, for the profiles that light it
    float3 worldPos : POSITION1;
    nointerpolation float material : TEXCOORD3; // ZZMI: the vertex colour's blue, which holds a face's material ID
    float2 uv1 : TEXCOORD4;
};

// The hull's smoothed normal in view space, or the view axis where it has none.
float3 outlineViewNormal(VSIn i) {
    float3 n = mul((float3x3)view, mul((float3x3)world, i.outline));
    float lengthSquared = dot(n, n);
    return lengthSquared > 1e-10 ? n * rsqrt(lengthSquared) : float3(0, 0, 1);
}

OutlineOut outlineBase(VSIn i, float4 viewPos) {
    OutlineOut o;
    o.width = 1;
    o.material = 0;
    o.facing = dot(outlineViewNormal(i), normalize(-viewPos.xyz));
    o.normal = mul((float3x3)world, i.outline);
    o.worldPos = mul(world, float4(i.pos, 1)).xyz;
    o.uv = textureUV(i.uv);
    o.uv1 = textureUV(i.uv1);
    return o;
}

// HoyoToon's ZZZ hull: it extrudes in view space along the smoothed normal, laid flat on the screen, by a width
// scaled by the vertex colour's red and, unlike the Genshin and Star Rail hulls, not by depth or field of view,
// and it is pushed slightly away from the camera. The game keeps that normal in a UV channel the viewer does not
// decode, so seam-averaged normals stand in; HoyoToon's width defaults to 0 and takes the game's material value,
// so 0.5 is a guess.
OutlineOut zzmiOutline(VSIn i) {
    float4 color = (flags & FLAG_VERTEX_COLOR) != 0 ? i.color : ZZMI_NEUTRAL_COLOR;
    float4 viewPos = mul(view, mul(world, float4(i.pos, 1)));
    OutlineOut o = outlineBase(i, viewPos);
    o.material = color.b;
    float3 smoothNormal = outlineViewNormal(i);
    float3 direction = float3(normalize(float3(smoothNormal.xy, 0.0001)).xy, 0.0001);
    float depth = abs(viewPos.z) * (2.414 / proj[1][1]);
    viewPos.xyz *= 1 + 0.0001 * lerp(0.1, 1, saturate(1 - depth));
    viewPos.xyz += direction * ZZMI_OUTLINE_WIDTH * color.r * 0.0015;
    o.pos = mul(proj, viewPos);
    return o;
}

// WuWa meshes can be in centimetres or metres. Limit the projected shell in pixels.
OutlineOut wwmiOutline(VSIn i) {
    float4 viewPos = mul(view, mul(world, float4(i.pos, 1)));
    OutlineOut o = outlineBase(i, viewPos);
    float pixel = 2 * abs(viewPos.z) / max(proj[1][1] * viewport.w, 1);
    viewPos.xy += outlineViewNormal(i).xy * pixel * clamp(viewport.w / 1080, 0.65, 2) * WWMI_OUTLINE_WIDTH;
    o.pos = mul(proj, viewPos);
    return o;
}

// EFMI's hull expands in clip space by a width that shrinks with distance and never drops below half a pixel,
// scaled by the light map slot's outline mask where the mod binds one there.
OutlineOut efmiOutline(VSIn i) {
    float4 viewPos = mul(view, mul(world, float4(i.pos, 1)));
    OutlineOut o = outlineBase(i, viewPos);
    o.facing = 1;
    o.pos = mul(proj, viewPos);
    float2 direction = mul(proj, float4(mul((float3x3)view, mul((float3x3)world, i.outline)), 0)).xy;
    float directionSquared = dot(direction, direction);
    if (directionSquared > 0) {
        float2 resolution = max(viewport.xy, 1);
        direction *= rsqrt(directionSquared);
        direction.x *= resolution.y / resolution.x;
        float halfFov = atan(1 / proj[1][1]);
        float w = o.pos.w;
        float2 offset = direction * (0.392699 / halfFov * EFMI_OUTLINE_WIDTH * saturate(w * halfFov * 4.583663) * 0.005);
        float2 minimum = min(max(w, 0), 1.570796 / halfFov) / resolution;
        offset = abs(offset) < minimum ? sign(offset) * minimum : offset;
        if ((flags & FLAG_OUTLINE_MASK) != 0) offset *= outlineWidthMap.SampleLevel(linearWrap, o.uv, 0).r;
        o.pos.xy += offset;
        float depthOffset = (flags & FLAG_FACE) != 0 ? EFMI_FACE_OUTLINE_DEPTH_OFFSET : 0;
        float4 pushed = mul(proj, float4(viewPos.xy, viewPos.z - depthOffset, 1));
        o.pos.z = pushed.z * w / pushed.w;
    }
    return o;
}

// The EFMI hull is lit like the surface without its maps: a darker tone where it faces away from the camera, and
// the rim.
float3 efmiOutlineColor(OutlineOut i, float3 albedo) {
    albedo *= EFMI_OUTLINE_BRIGHTNESS;
    bool skin = (flags & FLAG_EFMI_SKIN) != 0;
    bool hair = (flags & FLAG_HAIR) != 0;
    float3 n = dot(i.normal, i.normal) > 1e-10 ? normalize(i.normal) : float3(0, 0, 1);
    float3 v = normalize(eye.xyz - i.worldPos);
    float4 ramp = efmiRamp(dot(n, toonLight.xyz) + EFMI_RANGE_BIAS, hair);
    float occlusion = efmiShadow(i.worldPos, n);
    float lit = min(ramp.a, occlusion);
    float facing = smoothstep(0.25, 1, dot(n, view[2].xyz));
    float deep = saturate(ramp.a + (skin ? 1 : facing) * occlusion);
    float3 shadowTone, deepTone;
    efmiTones(albedo, shadowTone, deepTone);
    float3 surface = efmiRampTint(lerp(lerp(deepTone, shadowTone, deep), albedo * 0.96, lit), ramp.rgb);
    float3 radial = i.worldPos - mul(world, float4(0, 0, 0, 1)).xyz;
    radial.y = 0.000061;
    return efmiFinish(surface * efmiIrradiance(n, lit, skin), albedo, n, v,
                      i.worldPos, skin ? n : normalize(radial), 0, 0);
}

static const float3 OUTLINE_ADJUST_DEPTHS = float3(0.001, 2.0, 6.0);
static const float3 OUTLINE_ADJUST_SCALES = float3(0.01, 0.245, 0.6);

// HoyoToon's Star Rail hull: it extrudes in view space along the smoothed normal, tilted away from the camera,
// by a width that grows with the square root of the lens-scaled depth and scales with the vertex colour's
// alpha. On the face, StarRailNPRShader's mask hides it with the vertex colour's blue where the face turns to the
// camera.
OutlineOut srmiOutline(VSIn i) {
    float4 color = (flags & FLAG_VERTEX_COLOR) != 0 ? i.color : float4(1, 0.5, 0, 0.5);
    float3 smoothNormal = outlineViewNormal(i);
    float4 viewPos = mul(view, mul(world, float4(i.pos, 1)));
    OutlineOut o = outlineBase(i, viewPos);
    o.width = color.a;
    float3 toCamera = normalize(-viewPos.xyz);
    o.facing = dot(smoothNormal, toCamera);
    float width = sqrt(abs(viewPos.z) / proj[1][1]) * color.a * 0.05 * 0.187 * SRMI_OUTLINE_WIDTH;
    if ((flags & FLAG_FACE) != 0) {
        float3 forward = mul((float3x3)view, mul((float3x3)world, faceForward.xyz));
        forward = dot(forward, forward) > 1e-8 ? normalize(forward) : float3(0, 0, 1);
        width *= smoothstep(-0.02, 0, 1 - dot(forward, toCamera) - color.b);
    }
    viewPos.xyz += normalize(float3(smoothNormal.xy, -1)) * width;
    o.pos = mul(proj, viewPos);
    o.uv = textureUV(i.uv);
    return o;
}

// HoyoToon's Genshin hull: it extrudes in view space along the smoothed normal, flattened onto the screen, by a
// width that grows with distance in two linear pieces and scales with the vertex colour's alpha, and it is
// pushed slightly away from the camera.
OutlineOut vs_outline(VSIn i, uint id : SV_VertexID) {
    i = posedVertex(i, id);
    uint mode = toonMode();
    if (mode == TOON_SRMI) return srmiOutline(i);
    if (mode == TOON_ZZMI) return zzmiOutline(i);
    if (mode == TOON_WWMI) return wwmiOutline(i);
    if (mode == TOON_EFMI) return efmiOutline(i);
    float3 direction = mul((float3x3)view, mul((float3x3)world, i.outline));
    direction.z = 0;
    float lengthSquared = dot(direction, direction);
    direction = lengthSquared > 1e-10 ? direction * rsqrt(lengthSquared) : 0;

    float4 viewPos = mul(view, mul(world, float4(i.pos, 1)));
    OutlineOut o = outlineBase(i, viewPos);
    float depth = abs(viewPos.z) * toonState.x;
    float4 piece = depth < OUTLINE_ADJUST_DEPTHS.y
        ? float4(OUTLINE_ADJUST_DEPTHS.xy, OUTLINE_ADJUST_SCALES.xy)
        : float4(OUTLINE_ADJUST_DEPTHS.yz, OUTLINE_ADJUST_SCALES.yz);
    float depthScale = lerp(piece.z, piece.w, saturate((depth - piece.x) / max(piece.y - piece.x, 0.001)));
    float widthScale = (flags & FLAG_VERTEX_COLOR) != 0 ? i.color.a : 0.5;
    float width = GIMI_OUTLINE_WIDTH * 1.5 * depthScale * 0.414 * widthScale;
    viewPos.xyz *= 1 + 0.01 * lerp(0.1, 1, saturate(1 - depth));
    viewPos.xyz += width * direction;
    o.pos = mul(proj, viewPos);
    o.uv = textureUV(i.uv);
    return o;
}

float4 ps_outline(OutlineOut i) : SV_Target {
    // The hull past the silhouette faces sideways. Its far side faces away and is only visible through
    // openings such as a missing face.
    if (i.facing < -0.5 || i.width < 0.05) discard;
    if (cutout(i.uv, i.uv1)) discard;
    float3 albedo = 1;
    if ((flags & FLAG_DIFFUSE) != 0) {
        albedo = decodeDiffuse(i.uv).rgb;
        if ((flags & FLAG_DIFFUSE_SRGB) != 0) albedo = srgbToLinear(albedo);
    }
    uint mode = toonMode();
    if (mode == TOON_EFMI) {
        float3 outline = efmiOutlineColor(i, albedo * tint.rgb);
        return float4(linearToSrgb(efmiToneMap(outline)), 1);
    }
    // The character's outline colours follow the material ID the surface reads: the light map's, its neutral value
    // when the mesh has no light map, or a ZZMI face's vertex colour.
    bool characterOutline = (characterUse & CHARACTER_OUTLINE) != 0;
    float4 lightTexel = (flags & FLAG_LIGHT_MAP) != 0 ? lightMap.Sample(linearWrap, i.uv)
        : mode == TOON_ZZMI ? ZZMI_NEUTRAL_LIGHT : 0;
    float3 tint = GIMI_OUTLINE_COLOR;
    if (mode == TOON_ZZMI) {
        float NoL = dot(i.normal, i.normal) > 1e-10 ? saturate(dot(normalize(i.normal), toonLight.xyz)) : 1;
        float3 brightness = ZZMI_OUTLINE_BRIGHTNESS;
        uint id = (flags & FLAG_FACE) != 0 ? zzmiFaceMaterialIndex(i.material) : zzmiMaterialIndex(lightTexel.r);
        if (characterOutline) brightness = pow(character[15 + id].rgb * 0.5, 1.5);
        float value = max(albedo.r, max(albedo.g, albedo.b));
        float saturation = 1 - min(albedo.r, min(albedo.g, albedo.b)) / max(value, 1e-5);
        float light = 0.7 + 0.3 * saturate((NoL - 0.28) * 10);
        tint = brightness * (1 + 0.3333 * (saturation - value)) * (ZZMI_SHADOW * ZZMI_SUN * light + ZZMI_AMBIENT);
    } else if (mode == TOON_WWMI) {
        tint = WWMI_OUTLINE_COLOR;
    } else if (mode == TOON_SRMI) {
        tint = characterOutline ? character[8 + srmiMaterialIndex(lightTexel.a)].rgb : SRMI_OUTLINE_COLOR;
        // HoyoToon draws a Star Rail face's outline in its outline colour alone.
        if (characterOutline && (flags & FLAG_FACE) != 0) return float4(linearToSrgb(tint), 1);
    } else if (characterOutline) {
        // HoyoToon's Genshin outline is the material's colour, moved toward a fifth of the albedo by its intensity.
        uint id = gimiMaterialIndex(lightTexel.a);
        float intensity = id < 4 ? character[10][id] : character[11].x;
        return float4(linearToSrgb(lerp(character[5 + id].rgb, albedo * 0.203, intensity)), 1);
    }
    return float4(linearToSrgb(albedo * tint), 1);
}

float4 vs_ring(uint id : SV_VertexID) : SV_Position {
    float angle = 2 * PI * (id % RING_SEGMENTS) / RING_SEGMENTS;
    float3 p = ringCenter.xyz + ringU.xyz * cos(angle) + ringV.xyz * sin(angle);
    return mul(viewProj, mul(world, float4(p, 1)));
}

float4 ps_ring() : SV_Target {
    return ringColor;
}

// Keep grid spacing and fade in metres, scaling only the position sent to the camera.
struct FloorVertex {
    float4 pos : SV_Position;
    float2 xz : TEXCOORD0;
};

FloorVertex vs_floor(uint id : SV_VertexID) {
    const float2 corners[6] = {float2(-1,-1), float2(1,-1), float2(-1,1),
                               float2(-1,1), float2(1,-1), float2(1,1)};
    FloorVertex o;
    o.xz = 4 * corners[id];
    float2 worldXZ = o.xz * surface.w;
    o.pos = mul(viewProj, float4(worldXZ.x, 0, worldXZ.y, 1));
    return o;
}

float4 ps_floor(FloorVertex i) : SV_Target {
    float2 cell = i.xz * 4;
    float2 width = max(fwidth(cell), 0.0001);
    float2 lines = saturate(1.1 - abs(frac(cell + 0.5) - 0.5) / width) * (1 - smoothstep(0.25, 1, width));
    float grid = max(lines.x, lines.y);
    float fade = 1 - smoothstep(1.25, 4, length(i.xz));
    float alpha = fade * (0.58 + 0.18 * grid);
    float3 color = lerp(float3(0.13, 0.23, 0.28), float3(0.36, 0.68, 0.72), grid);
    return float4(color * alpha, alpha);
}

// A tool's markers over the model, such as the liquid emitter's: unlit, in model space, display-referred and
// premultiplied.
struct OverlayIn {
    float3 pos : POSITION;
    float4 color : COLOR;
};

struct OverlayOut {
    float4 pos : SV_Position;
    float4 color : COLOR;
};

OverlayOut vs_overlay(OverlayIn i) {
    OverlayOut o;
    o.pos = mul(viewProj, mul(world, float4(i.pos, 1)));
    o.color = i.color;
    return o;
}

float4 ps_overlay(OverlayOut i) : SV_Target {
    return i.color;
}
